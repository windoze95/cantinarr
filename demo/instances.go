// instances.go — instance management (CRUD, per-user pins, webhook stub) and
// the arr-proxy dispatcher /api/instances/{instanceID}/* (srv-instances §1–2,
// app-admin §4, gap-plan §1.9).
//
// Created/deleted instances go straight into the shared registry
// (registerInstance/removeInstance) so config, per-user defaults, pins, and
// the proxy stay coherent. All rendering goes through copies so no shared
// pointer escapes a lock. Credentials are never stored or served: the only
// credential STATE the demo keeps is which qBittorrent instances are in the
// API-key shape (instMgmtQbitKeyed), because the editor opens on it.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// instMgmtMediaRoot is the single configured media root (contract.md §3).
const instMgmtMediaRoot = "/media"

// instMgmtServiceTypes is the exact service_type enum (srv-instances §0).
var instMgmtServiceTypes = map[string]bool{
	serviceRadarr: true, serviceSonarr: true, serviceChaptarr: true, serviceLidarr: true,
	serviceSabnzbd: true, serviceQbittorrent: true, serviceNzbget: true,
	serviceTransmission: true, serviceDeluge: true, serviceRutorrent: true,
	serviceTautulli: true, serviceTracearr: true, serviceTdarr: true,
	serviceJellyfin: true, serviceEmby: true, servicePlex: true, serviceAudiobookshelf: true,
}

const instMgmtEnumError = "service_type must be one of 'radarr', 'sonarr', 'chaptarr', 'lidarr', 'sabnzbd', 'qbittorrent', 'nzbget', 'transmission', 'deluge', 'rutorrent', 'tautulli', 'tracearr', 'tdarr', 'jellyfin', 'emby', 'plex', 'audiobookshelf'"

const instMgmtMediaServerEnumError = "service_type must be a media server type ('jellyfin', 'emby', 'plex')"

// ─── Domain-local overlay state ─────────────────────────

var (
	instMgmtMu         sync.Mutex
	instMgmtSortOrders = map[string]int{}  // instance id -> sort_order (absent = 0)
	instMgmtWebhookSet = map[string]bool{} // instance id -> webhook already configured
	// instMgmtQbitKeyed records which qBittorrent instances are stored in the
	// API-key credential shape (qBittorrent 5.2+) rather than the WebUI
	// username+password shape. The demo stores no credential values, so the
	// shape IS the stored state: it is what has_api_key reports, and what the
	// create/update/test rules merge the submitted fields against.
	instMgmtQbitKeyed  = map[string]bool{instQbittorrent: true}
	instMgmtTdarrKeyed = map[string]bool{instTdarr: true}
)

// instMgmtQbitKeyedOf reports whether a qBittorrent instance holds an API key.
func instMgmtQbitKeyedOf(id string) bool {
	instMgmtMu.Lock()
	defer instMgmtMu.Unlock()
	return instMgmtQbitKeyed[id]
}

// instMgmtSetQbitKeyed records the credential shape a save landed on.
func instMgmtSetQbitKeyed(id string, keyed bool) {
	instMgmtMu.Lock()
	defer instMgmtMu.Unlock()
	if keyed {
		instMgmtQbitKeyed[id] = true
		return
	}
	delete(instMgmtQbitKeyed, id)
}

func instMgmtTdarrKeyedOf(id string) bool {
	instMgmtMu.Lock()
	defer instMgmtMu.Unlock()
	return instMgmtTdarrKeyed[id]
}

func instMgmtSetTdarrKeyed(id string, keyed bool) {
	instMgmtMu.Lock()
	defer instMgmtMu.Unlock()
	if keyed {
		instMgmtTdarrKeyed[id] = true
		return
	}
	delete(instMgmtTdarrKeyed, id)
}

// instMgmtResolve returns a defensive copy of the instance with the given id,
// or nil when unknown.
func instMgmtResolve(id string) *DemoInstance {
	var cp *DemoInstance
	withInstance(id, func(i *DemoInstance) {
		c := *i
		c.MediaPathMappings = append([]map[string]string{}, i.MediaPathMappings...)
		c.MediaServerConfig = i.MediaServerConfig.clone()
		cp = &c
	})
	return cp
}

// instMgmtWith mutates an instance under the state lock; reports whether it
// exists. fn must only set plain fields.
func instMgmtWith(id string, fn func(*DemoInstance)) bool {
	return withInstance(id, fn)
}

// instMgmtAll returns copies of every live instance, unsorted.
func instMgmtAll() []*DemoInstance {
	out := []*DemoInstance{}
	for _, i := range allInstances() {
		if cp := instMgmtResolve(i.ID); cp != nil {
			out = append(out, cp)
		}
	}
	return out
}

func instMgmtSortOrderOf(id string) int {
	instMgmtMu.Lock()
	defer instMgmtMu.Unlock()
	return instMgmtSortOrders[id]
}

// instMgmtJSON renders one instanceResponse. url/username/media_path_mappings
// keys are always present (editor prefill); secrets never appear. has_api_key
// rides only on qBittorrent rows stored in the API-key shape (the real field
// is omitempty and the editor reads only == true), so the editor opens on the
// right credential form without ever seeing the key.
func instMgmtJSON(inst *DemoInstance) map[string]any {
	mappings := make([]map[string]string, 0, len(inst.MediaPathMappings))
	for _, m := range inst.MediaPathMappings {
		mappings = append(mappings, map[string]string{
			"arr_path":       m["arr_path"],
			"cantinarr_path": m["cantinarr_path"],
		})
	}
	out := map[string]any{
		"id":                  inst.ID,
		"service_type":        inst.ServiceType,
		"name":                inst.Name,
		"url":                 inst.URL,
		"username":            inst.Username,
		"is_default":          inst.IsDefault,
		"tag_requests":        inst.TagRequests,
		"auto_add_users":      inst.AutoAddUsers,
		"sort_order":          instMgmtSortOrderOf(inst.ID),
		"media_downloads":     inst.MediaDownloads,
		"media_path_mappings": mappings,
	}
	if inst.ServiceType == serviceQbittorrent && instMgmtQbitKeyedOf(inst.ID) {
		out["has_api_key"] = true
	}
	if inst.ServiceType == serviceTdarr && instMgmtTdarrKeyedOf(inst.ID) {
		out["has_api_key"] = true
	}
	// media_server_config is present only for media servers, and only in its
	// public shape — the server-managed link identity (client id, the Plex
	// owner) is never served.
	if cfg := inst.MediaServerConfig; cfg != nil && isMediaServerType(inst.ServiceType) {
		msc := map[string]any{
			"public_address": cfg.PublicAddress,
			"library_ids":    append([]string{}, cfg.LibraryIDs...),
		}
		if cfg.MachineIdentifier != "" {
			msc["machine_identifier"] = cfg.MachineIdentifier
		}
		if cfg.AutoApprove {
			msc["auto_approve"] = true
		}
		out["media_server_config"] = msc
		if cfg.AvailabilityScan != nil {
			msc["availability_scan"] = cfg.AvailabilityScan
		}
	}
	return out
}

// ─── Request body shapes ────────────────────────────────

type instMgmtMapping struct {
	ArrPath       string `json:"arr_path"`
	CantinarrPath string `json:"cantinarr_path"`
}

type instMgmtBody struct {
	ID                string             `json:"id"`
	ServiceType       string             `json:"service_type"`
	Name              string             `json:"name"`
	URL               string             `json:"url"`
	APIKey            string             `json:"api_key"`
	Username          string             `json:"username"`
	Password          string             `json:"password"`
	IsDefault         bool               `json:"is_default"`
	TagRequests       *bool              `json:"tag_requests"`
	AutoAddUsers      *bool              `json:"auto_add_users"`
	SortOrder         *int               `json:"sort_order"`
	MediaPathMappings *[]instMgmtMapping `json:"media_path_mappings"` // nil = key omitted
	// MediaServerConfig is nil when the key is omitted (keep stored),
	// non-nil when present (replace).
	MediaServerConfig *instMgmtMediaServerBody `json:"media_server_config"`
	// PlexLinkPin references a PIN link this admin already approved. The
	// token it yields is held server-side and never travels to the app.
	PlexLinkPin int64 `json:"plex_link_pin"`
	// Tdarr can run without auth. Removing a stored key must be explicit so a
	// blank write-only field on an ordinary edit still means "keep it".
	ClearAPIKey bool `json:"clear_api_key"`
}

// instMgmtMediaServerBody is the media-server config as an admin sends it.
// The server-managed fields (client id, Plex owner) are deliberately absent:
// they are recorded by the PIN link, never taken from a request.
type instMgmtMediaServerBody struct {
	AvailabilityScan  *demoScanConfig `json:"availability_scan"`
	PublicAddress     string          `json:"public_address"`
	LibraryIDs        []string        `json:"library_ids"`
	MachineIdentifier string          `json:"machine_identifier"`
	AutoApprove       bool            `json:"auto_approve"`
}

func instMgmtIsArrType(st string) bool {
	return st == serviceRadarr || st == serviceSonarr || st == serviceChaptarr || st == serviceLidarr
}

// instMgmtValidateMediaServerConfig turns the request shape into the stored
// one, or returns the message to answer 400 with. A Plex instance must name
// the server it shares — without a machine identifier there is nothing to
// invite anyone to.
func instMgmtValidateMediaServerConfig(serviceType string, body *instMgmtMediaServerBody) (*DemoMediaServerConfig, string) {
	if body == nil {
		return nil, ""
	}
	if !isMediaServerType(serviceType) {
		return nil, "media_server_config is supported only for media servers ('jellyfin', 'emby', 'plex')"
	}
	address := strings.TrimRight(strings.TrimSpace(body.PublicAddress), "/")
	if address != "" {
		pu, err := url.Parse(address)
		if err != nil || !pu.IsAbs() || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			return nil, "invalid media_server_config: public_address must be an absolute http or https URL"
		}
		if pu.User != nil || pu.RawQuery != "" || pu.Fragment != "" {
			return nil, "invalid media_server_config: public_address must not contain credentials, a query string, or a fragment"
		}
	}
	ids := []string{}
	for _, id := range body.LibraryIDs {
		if len(id) > 128 {
			return nil, "invalid media_server_config: library id is too long"
		}
		if strings.ContainsAny(id, "/\\ ") {
			return nil, "invalid media_server_config: library id contains invalid characters"
		}
		ids = append(ids, id)
	}
	machine := strings.TrimSpace(body.MachineIdentifier)
	if len(machine) > 128 {
		return nil, "invalid media_server_config: machine identifier is too long"
	}
	if strings.ContainsAny(machine, "/\\ ") {
		return nil, "invalid media_server_config: machine identifier contains invalid characters"
	}
	if serviceType == servicePlex && machine == "" {
		return nil, "pick the Plex server to share (media_server_config.machine_identifier)"
	}
	if serviceType == servicePlex && address == "" {
		address = plexPublicAddress
	}
	scan := body.AvailabilityScan
	if scan != nil {
		if !demoVideoProvider(serviceType) || !demoValidLibraries(serviceType, scan.LibraryIDs) ||
			(scan.Enabled && len(scan.LibraryIDs) == 0) {
			return nil, "select valid movie or TV libraries for availability scanning"
		}
		scan.LibraryIDs = append([]string{}, scan.LibraryIDs...)
	}
	return &DemoMediaServerConfig{
		AvailabilityScan:  scan,
		PublicAddress:     address,
		LibraryIDs:        ids,
		MachineIdentifier: machine,
		AutoApprove:       body.AutoApprove,
	}, ""
}

// instMgmtPlexLinkOK reports whether a Plex save carries a usable link: either
// an approved pin from this session, or a stored token on the instance being
// edited. Message is "" when it does.
func instMgmtPlexLinkOK(body *instMgmtBody, existing *DemoInstance) string {
	if body.PlexLinkPin != 0 {
		if !instMgmtPlexPinApproved(body.PlexLinkPin) {
			return "the Plex link is not approved yet"
		}
		return ""
	}
	if existing != nil && existing.MediaServerConfig != nil && existing.MediaServerConfig.MachineIdentifier != "" {
		return "" // editing an instance whose token is already stored
	}
	return "link a Plex account first"
}

// instMgmtValidateURL enforces the create/update URL rules and returns the
// trimmed URL or an error message ("" = ok).
func instMgmtValidateURL(raw string) (string, string) {
	pu, err := url.Parse(raw)
	if err != nil || !pu.IsAbs() || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		return "", "url must be an absolute http or https URL"
	}
	if pu.User != nil || pu.RawQuery != "" || pu.Fragment != "" {
		return "", "url must not contain credentials, a query string, or a fragment"
	}
	return strings.TrimRight(raw, "/"), ""
}

// instMgmtMappingsDerive converts request mappings to the stored shape and
// derives the media_downloads flag (any cantinarr_path under the media root).
func instMgmtMappingsDerive(in []instMgmtMapping) ([]map[string]string, bool) {
	stored := make([]map[string]string, 0, len(in))
	downloads := false
	for _, m := range in {
		stored = append(stored, map[string]string{
			"arr_path":       m.ArrPath,
			"cantinarr_path": m.CantinarrPath,
		})
		if m.CantinarrPath == instMgmtMediaRoot || strings.HasPrefix(m.CantinarrPath, instMgmtMediaRoot+"/") {
			downloads = true
		}
	}
	return stored, downloads
}

// instMgmtClearDefaults clears is_default on every instance of the type
// except exceptID. Snapshot first, then per-id mutations (no accessor
// nesting).
func instMgmtClearDefaults(serviceType, exceptID string) {
	for _, i := range instMgmtAll() {
		if i.ServiceType == serviceType && i.ID != exceptID && i.IsDefault {
			instMgmtWith(i.ID, func(inst *DemoInstance) { inst.IsDefault = false })
		}
	}
}

// ─── Register ───────────────────────────────────────────

// registerInstances mounts instance CRUD (admin) and the arr-proxy dispatcher
// on the authenticated /api router.
func registerInstances(r chi.Router) {
	admin := r.With(requireAdmin)

	admin.Get("/instances", instMgmtHandleList)
	admin.Post("/instances", instMgmtHandleCreate)
	admin.Get("/instances/media-roots", instMgmtHandleMediaRoots)
	admin.Post("/instances/test", instMgmtHandleTest)
	// The libraries a media server reports, for the shared-libraries picker.
	// Same candidate body and credential fallback as /test, so an edit form
	// can list libraries without retyping the key.
	admin.Post("/instances/media-server/libraries", instMgmtHandleMediaServerLibraries)
	// Plex: the PIN link that yields an instance's token (held server-side,
	// referenced by pin id on save) and the linked account's owned servers.
	admin.Post("/instances/plex/link/begin", instMgmtHandlePlexLinkBegin)
	admin.Post("/instances/plex/link/check", instMgmtHandlePlexLinkCheck)
	admin.Post("/instances/plex/servers", instMgmtHandlePlexServers)
	admin.Put("/instances/{instanceID}", instMgmtHandleUpdate)
	admin.Delete("/instances/{instanceID}", instMgmtHandleDelete)
	admin.Get("/instances/{instanceID}/users", instMgmtHandleGetUsers)
	admin.Put("/instances/{instanceID}/users", instMgmtHandlePutUsers)
	// The grant view of the same screen: which users hold an access grant on
	// which instance of this service type, and (PUT) grant this instance to
	// an exact set of users WITHOUT moving anyone's default.
	admin.Get("/instances/{instanceID}/grant-users", instMgmtHandleGetGrantUsers)
	admin.Put("/instances/{instanceID}/grant-users", instMgmtHandlePutGrantUsers)
	admin.Get("/instances/{instanceID}/assignments", instMgmtHandleAssignments)
	admin.Patch("/instances/{instanceID}/assignments", instMgmtHandleAssignments)
	admin.Post("/instances/{instanceID}/webhook", instMgmtHandleWebhook)
	admin.Get("/instances/{instanceID}/webhook", instMgmtHandleWebhookStatus)

	// The proxy dispatcher — ANY method, any deeper path. Authorization
	// (admin full access vs non-admin GET-only allowlist bound to the
	// effective instance) is enforced HERE so the fakes can assume it.
	r.HandleFunc("/instances/{instanceID}/*", instMgmtHandleProxy)
}

// ─── CRUD handlers ──────────────────────────────────────

func instMgmtHandleList(w http.ResponseWriter, _ *http.Request) {
	list := instMgmtAll()
	sort.Slice(list, func(a, b int) bool {
		ia, ib := list[a], list[b]
		if ia.ServiceType != ib.ServiceType {
			return ia.ServiceType < ib.ServiceType
		}
		sa, sb := instMgmtSortOrderOf(ia.ID), instMgmtSortOrderOf(ib.ID)
		if sa != sb {
			return sa < sb
		}
		if ia.Name != ib.Name {
			return ia.Name < ib.Name
		}
		return ia.ID < ib.ID
	})
	out := make([]map[string]any, 0, len(list))
	for _, i := range list {
		out = append(out, instMgmtJSON(i))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

func instMgmtHandleMediaRoots(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, []string{instMgmtMediaRoot})
}

func instMgmtHandleCreate(w http.ResponseWriter, r *http.Request) {
	var body instMgmtBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !instMgmtServiceTypes[body.ServiceType] {
		writeErr(w, http.StatusBadRequest, instMgmtEnumError)
		return
	}
	if body.ClearAPIKey && body.ServiceType != serviceTdarr {
		writeErr(w, http.StatusBadRequest, "clear_api_key is supported only for tdarr")
		return
	}
	if body.ClearAPIKey && body.APIKey != "" {
		writeErr(w, http.StatusBadRequest, "api_key and clear_api_key cannot both be set")
		return
	}
	if body.TagRequests != nil && *body.TagRequests && !instMgmtIsArrType(body.ServiceType) {
		writeErr(w, http.StatusBadRequest, "requester tagging requires Radarr, Sonarr, Chaptarr or Lidarr")
		return
	}
	if body.AutoAddUsers != nil && *body.AutoAddUsers && !instMgmtIsArrType(body.ServiceType) {
		writeErr(w, http.StatusBadRequest, "automatic assignment requires an automation instance")
		return
	}
	if body.Name == "" || body.URL == "" {
		writeErr(w, http.StatusBadRequest, "name and url are required")
		return
	}
	trimmedURL, msg := instMgmtValidateURL(body.URL)
	if msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	// A create has nothing stored to merge against: the credentials are
	// exactly what was submitted.
	creds := instMgmtCredentialsFrom(body.ServiceType, &body, nil)
	if body.ServiceType == servicePlex {
		// Plex carries no api key: the PIN link is the credential.
		if msg := instMgmtPlexLinkOK(&body, nil); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	} else if msg := instMgmtValidateCredentials(body.ServiceType, creds); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	mediaServerConfig, msMsg := instMgmtValidateMediaServerConfig(body.ServiceType, body.MediaServerConfig)
	if msMsg != "" {
		writeErr(w, http.StatusBadRequest, msMsg)
		return
	}
	if isMediaServerType(body.ServiceType) && mediaServerConfig == nil {
		// A media server with no config still needs the zero one, so the
		// stored row is never a half-configured document.
		mediaServerConfig, msMsg = instMgmtValidateMediaServerConfig(
			body.ServiceType, &instMgmtMediaServerBody{})
		if msMsg != "" {
			writeErr(w, http.StatusBadRequest, msMsg)
			return
		}
	}
	mappings := []map[string]string{}
	mediaDownloads := false
	if body.MediaPathMappings != nil && len(*body.MediaPathMappings) > 0 {
		if !instMgmtIsArrType(body.ServiceType) {
			writeErr(w, http.StatusBadRequest,
				"media path mappings are supported only for Radarr, Sonarr, Chaptarr, and Lidarr")
			return
		}
		mappings, mediaDownloads = instMgmtMappingsDerive(*body.MediaPathMappings)
	}

	isDefault := body.IsDefault
	if body.ServiceType == serviceChaptarr || body.ServiceType == serviceLidarr || isMediaServerType(body.ServiceType) {
		// Chaptarr, Lidarr, and the media servers are never a global default:
		// access to them is the per-user grant, not a fallback everyone inherits.
		isDefault = false
	}
	inst := &DemoInstance{
		ID:                body.ServiceType + "-" + uuid.NewString()[:8],
		ServiceType:       body.ServiceType,
		Name:              body.Name,
		URL:               trimmedURL,
		Username:          creds.username,
		IsDefault:         isDefault,
		TagRequests:       body.TagRequests != nil && *body.TagRequests,
		AutoAddUsers:      instMgmtIsArrType(body.ServiceType) && (body.AutoAddUsers == nil || *body.AutoAddUsers),
		MediaDownloads:    mediaDownloads,
		MediaPathMappings: mappings,
		MediaServerConfig: mediaServerConfig,
	}
	if isDefault {
		instMgmtClearDefaults(inst.ServiceType, inst.ID)
	}
	registerInstance(inst)
	if body.SortOrder != nil {
		instMgmtMu.Lock()
		instMgmtSortOrders[inst.ID] = *body.SortOrder
		instMgmtMu.Unlock()
	}
	if inst.ServiceType == serviceQbittorrent {
		instMgmtSetQbitKeyed(inst.ID, creds.hasKey)
	}
	if inst.ServiceType == serviceTdarr {
		instMgmtSetTdarrKeyed(inst.ID, creds.hasKey)
	}

	writeJSON(w, http.StatusCreated, instMgmtJSON(instMgmtResolve(inst.ID)))
}

// ─── Credential rules ───────────────────────────────────

// instMgmtCredentials is the credential state a save or test validates:
// presence of a key and a password (the demo never stores the values) and
// the username. Mirrors the merged *Instance the real handler validates.
type instMgmtCredentials struct {
	hasKey      bool
	username    string
	hasPassword bool
}

// instMgmtCredentialsFrom merges the submitted credentials over the stored
// ones the way the real Update/TestConnection do: credentials are write-only,
// so a blank field keeps the stored value. existing is nil on a create.
//
// For qBittorrent the shape the admin sent then wins (applyQbittorrentAuthMode,
// instance/handler.go): a submitted key clears the stored username and
// password, a submitted username or password clears the stored key, and a
// request carrying neither keeps what is stored. The demo stores no password,
// so "a password is stored" is modelled as "the instance is in the password
// shape" — which is why a key→password switch must carry both the username
// and the password in one request, exactly the real outcome.
func instMgmtCredentialsFrom(serviceType string, body *instMgmtBody, existing *DemoInstance) instMgmtCredentials {
	creds := instMgmtCredentials{
		hasKey:      body.APIKey != "",
		username:    body.Username,
		hasPassword: body.Password != "",
	}
	if existing != nil {
		storedKeyed := true
		if serviceType == serviceQbittorrent {
			storedKeyed = instMgmtQbitKeyedOf(existing.ID)
		} else if serviceType == serviceTdarr {
			storedKeyed = instMgmtTdarrKeyedOf(existing.ID)
		}
		// Every stored instance was saved with the credential its type
		// requires, so a blank field falls back to a present stored value.
		if !creds.hasKey {
			creds.hasKey = storedKeyed
		}
		if creds.username == "" {
			creds.username = existing.Username
		}
		if !creds.hasPassword {
			creds.hasPassword = !storedKeyed || serviceType != serviceQbittorrent
		}
	}
	if serviceType == serviceQbittorrent {
		switch {
		case body.APIKey != "":
			creds.username, creds.hasPassword = "", false
		case body.Username != "" || body.Password != "":
			creds.hasKey = false
		}
	}
	if serviceType == serviceTdarr && body.ClearAPIKey {
		creds.hasKey = false
	}
	return creds
}

// instMgmtValidateCredentials enforces the per-type required credentials
// (validateRequiredFields, instance/handler.go); "" when satisfied. Plex is
// validated by its PIN link instead (instMgmtPlexLinkOK).
func instMgmtValidateCredentials(serviceType string, creds instMgmtCredentials) string {
	switch serviceType {
	case serviceQbittorrent:
		// Either shape: an API key (qBittorrent 5.2+) or the WebUI username
		// and password. Storage holds one or the other, never both.
		if !creds.hasKey && (creds.username == "" || !creds.hasPassword) {
			return "an API key, or a username and password, is required for qbittorrent"
		}
	case serviceNzbget:
		if creds.username == "" || !creds.hasPassword {
			return fmt.Sprintf("username and password are required for %s", serviceType)
		}
	case serviceTransmission, serviceRutorrent, serviceTdarr:
		// Authentication is optional for these services. Tdarr uses an optional
		// API key; Transmission and ruTorrent use optional username/password.
	case serviceDeluge:
		if !creds.hasPassword {
			return "password is required for deluge"
		}
	case servicePlex:
		// The PIN link is the credential.
	default: // radarr, sonarr, chaptarr, lidarr, sabnzbd, tautulli, tracearr
		if !creds.hasKey {
			return "name, url, and api_key are required"
		}
	}
	return ""
}

func instMgmtHandleUpdate(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	id := chi.URLParam(r, "instanceID")
	existing := instMgmtResolve(id)
	if existing == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	var body instMgmtBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// service_type is immutable — the stored type wins.
	serviceType := existing.ServiceType
	if body.ClearAPIKey && serviceType != serviceTdarr {
		writeErr(w, http.StatusBadRequest, "clear_api_key is supported only for tdarr")
		return
	}
	if body.ClearAPIKey && body.APIKey != "" {
		writeErr(w, http.StatusBadRequest, "api_key and clear_api_key cannot both be set")
		return
	}
	if body.TagRequests != nil && *body.TagRequests && !instMgmtIsArrType(serviceType) {
		writeErr(w, http.StatusBadRequest, "requester tagging requires Radarr, Sonarr, Chaptarr or Lidarr")
		return
	}
	if body.AutoAddUsers != nil && *body.AutoAddUsers && !instMgmtIsArrType(serviceType) {
		writeErr(w, http.StatusBadRequest, "automatic assignment requires an automation instance")
		return
	}
	if body.Name == "" || body.URL == "" {
		writeErr(w, http.StatusBadRequest, "name and url are required")
		return
	}
	trimmedURL, msg := instMgmtValidateURL(body.URL)
	if msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	var newMappings []map[string]string
	newDownloads := false
	if body.MediaPathMappings != nil {
		if len(*body.MediaPathMappings) > 0 && !instMgmtIsArrType(serviceType) {
			writeErr(w, http.StatusBadRequest,
				"media path mappings are supported only for Radarr, Sonarr, Chaptarr, and Lidarr")
			return
		}
		newMappings, newDownloads = instMgmtMappingsDerive(*body.MediaPathMappings)
	}
	// Credentials are write-only: blank fields keep the stored values, then
	// the per-type rule runs on the merged result (for qBittorrent, the
	// submitted shape wins first).
	creds := instMgmtCredentialsFrom(serviceType, &body, existing)
	if serviceType == servicePlex {
		if msg := instMgmtPlexLinkOK(&body, existing); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	} else if msg := instMgmtValidateCredentials(serviceType, creds); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	mediaServerConfig, msMsg := instMgmtValidateMediaServerConfig(serviceType, body.MediaServerConfig)
	if msMsg != "" {
		writeErr(w, http.StatusBadRequest, msMsg)
		return
	}
	isDefault := body.IsDefault
	if serviceType == serviceChaptarr || serviceType == serviceLidarr || isMediaServerType(serviceType) {
		isDefault = false
	}
	if isDefault {
		instMgmtClearDefaults(serviceType, id)
	}
	instMgmtWith(id, func(inst *DemoInstance) {
		if (serviceType == serviceRadarr || serviceType == serviceSonarr) &&
			(inst.URL != trimmedURL || inst.Username != creds.username || body.APIKey != "" || body.ClearAPIKey) {
			inst.RequestGeneration++
		}
		inst.Name = body.Name
		inst.URL = trimmedURL
		// The merged username: the submitted one, else the stored one — and
		// for a qBittorrent instance that just moved to an API key, "".
		inst.Username = creds.username
		inst.IsDefault = isDefault
		if body.TagRequests != nil {
			inst.TagRequests = *body.TagRequests
		}
		if body.AutoAddUsers != nil {
			inst.AutoAddUsers = *body.AutoAddUsers
		}
		if body.MediaPathMappings != nil { // omitted key = keep current mappings
			inst.MediaPathMappings = newMappings
			inst.MediaDownloads = newDownloads
		}
		if mediaServerConfig != nil { // omitted key = keep stored config
			if mediaServerConfig.AvailabilityScan == nil && inst.MediaServerConfig != nil {
				mediaServerConfig.AvailabilityScan = inst.MediaServerConfig.AvailabilityScan
			}
			inst.MediaServerConfig = mediaServerConfig
		}
	})
	if body.SortOrder != nil {
		instMgmtMu.Lock()
		instMgmtSortOrders[id] = *body.SortOrder
		instMgmtMu.Unlock()
	}
	if serviceType == serviceQbittorrent {
		instMgmtSetQbitKeyed(id, creds.hasKey)
	}
	if serviceType == serviceTdarr {
		instMgmtSetTdarrKeyed(id, creds.hasKey)
	}
	if demoVideoProvider(serviceType) {
		demoAvailabilityConfigChanged(existing, instMgmtResolve(id))
	}
	// The re-rendered row, so the editor reopens on the shape it just saved.
	writeJSON(w, http.StatusOK, instMgmtJSON(instMgmtResolve(id)))
}

// instMgmtHandleTest — POST /api/instances/test. Mirrors resolveTestInstance:
// with an id, the stored service type and credentials are merged under the
// candidate first; without one, the enum and the per-type credential rule
// are checked on the body alone. The demo never dials anything, so a valid
// candidate always passes.
func instMgmtHandleTest(w http.ResponseWriter, r *http.Request) {
	var body instMgmtBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	serviceType := body.ServiceType
	var existing *DemoInstance
	if body.ID != "" {
		existing = instMgmtResolve(body.ID)
		if existing == nil {
			writeErr(w, http.StatusNotFound, "instance not found")
			return
		}
		serviceType = existing.ServiceType
	}
	if !instMgmtServiceTypes[serviceType] {
		writeErr(w, http.StatusBadRequest, instMgmtEnumError)
		return
	}
	if body.ClearAPIKey && serviceType != serviceTdarr {
		writeErr(w, http.StatusBadRequest, "clear_api_key is supported only for tdarr")
		return
	}
	if body.ClearAPIKey && body.APIKey != "" {
		writeErr(w, http.StatusBadRequest, "api_key and clear_api_key cannot both be set")
		return
	}
	// The test doesn't need a name (the real handler defaults it), so the
	// shared validation only enforces the URL and the credentials.
	if body.URL == "" {
		writeErr(w, http.StatusBadRequest, "name and url are required")
		return
	}
	if _, msg := instMgmtValidateURL(body.URL); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	creds := instMgmtCredentialsFrom(serviceType, &body, existing)
	if serviceType == servicePlex {
		if msg := instMgmtPlexLinkOK(&body, existing); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	} else if msg := instMgmtValidateCredentials(serviceType, creds); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func instMgmtHandleDelete(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	id := chi.URLParam(r, "instanceID")
	inst := instMgmtResolve(id)
	if inst == nil {
		// Quirk parity: the real store error is not special-cased to 404.
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("instance not found: %s", id))
		return
	}
	// The seeded chaptarr instance always has a pending book request in the
	// demo (user 2's approvals-loop fixture), so its delete demonstrates the
	// pending-book-requests guard.
	if inst.ID == instChaptarr {
		writeErr(w, http.StatusConflict,
			"instance has pending book requests: cannot delete instance while 1 book request(s) await approval")
		return
	}
	removeInstance(id)
	// Deleting the stored default leaves the type defaultless; promote the
	// first survivor so admin views keep exactly one default per type.
	if inst.IsDefault && inst.ServiceType != serviceChaptarr {
		for _, s := range instMgmtAll() {
			if s.ServiceType == inst.ServiceType {
				instMgmtWith(s.ID, func(i *DemoInstance) { i.IsDefault = true })
				break
			}
		}
	}
	instMgmtMu.Lock()
	delete(instMgmtSortOrders, id)
	delete(instMgmtWebhookSet, id)
	delete(instMgmtQbitKeyed, id)
	delete(instMgmtTdarrKeyed, id)
	instMgmtMu.Unlock()
	// Access rows pointing at the deleted instance go with it: the grants,
	// and any media-server accounts recorded against it.
	dropInstanceGrants(id)
	msvDropInstance(id)
	if demoVideoProvider(inst.ServiceType) {
		msvMu.Lock()
		for _, associations := range demoHouseholds {
			delete(associations, id)
		}
		msvMu.Unlock()
		demoAvailabilityConfigChanged(inst, nil)
	}
	// Per-user pins pointing at the deleted instance are removed (chaptarr
	// grants revoked).
	for _, u := range allUsers() {
		withUser(u.ID, func(uu *DemoUser) {
			for st, pinned := range uu.DefaultInstances {
				if pinned == id {
					delete(uu.DefaultInstances, st)
				}
			}
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// ─── Plex link + media-server libraries ─────────────────

var (
	// instMgmtPlexApproved records pin ids this admin already approved, so a
	// save can reference one. A pin is consumed on save, like the real
	// server's short-lived link record.
	instMgmtPlexApproved = map[int64]bool{}
)

// instMgmtPlexPinApproved reports whether a pin was approved and is still
// usable for a save.
func instMgmtPlexPinApproved(pinID int64) bool {
	instMgmtMu.Lock()
	defer instMgmtMu.Unlock()
	return instMgmtPlexApproved[pinID]
}

// instMgmtHandlePlexLinkBegin — POST /api/instances/plex/link/begin. Mints the
// PIN the admin approves at plex.tv. The token it yields never travels to the
// app; the save references the pin id instead.
func instMgmtHandlePlexLinkBegin(w http.ResponseWriter, _ *http.Request) {
	pinID, code, link := plexBeginPin()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"pin_id": pinID, "code": code, "url": link})
}

// instMgmtHandlePlexLinkCheck — POST /api/instances/plex/link/check. linked
// false means the admin has not approved it yet; an unknown or consumed pin is
// the same thing plex.tv's own expiry looks like.
func instMgmtHandlePlexLinkCheck(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PinID int64 `json:"pin_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PinID == 0 {
		writeErr(w, http.StatusBadRequest, "pin_id required")
		return
	}
	if instMgmtPlexPinApproved(req.PinID) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"linked": true, "account": plexDemoAccount})
		return
	}
	approved, found := plexPollPin(req.PinID)
	if !found {
		writeErr(w, http.StatusNotFound, "the Plex link has expired; link the account again")
		return
	}
	if !approved {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"linked": false})
		return
	}
	instMgmtMu.Lock()
	instMgmtPlexApproved[req.PinID] = true
	instMgmtMu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"linked": true, "account": plexDemoAccount})
}

// instMgmtHandlePlexServers — POST /api/instances/plex/servers. The owned
// servers of the linked account, for the editor's server picker: by approved
// pin when creating, by stored instance id when editing.
func instMgmtHandlePlexServers(w http.ResponseWriter, r *http.Request) {
	var body instMgmtBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.ID != "" {
		existing := instMgmtResolve(body.ID)
		if existing == nil {
			writeErr(w, http.StatusNotFound, "instance not found")
			return
		}
		if existing.ServiceType != servicePlex {
			writeErr(w, http.StatusBadRequest, "service_type must be plex")
			return
		}
	} else if body.ServiceType != servicePlex {
		writeErr(w, http.StatusBadRequest, "service_type must be plex")
		return
	} else if !instMgmtPlexPinApproved(body.PlexLinkPin) {
		writeErr(w, http.StatusBadGateway,
			"could not list the account's servers; relink the Plex account")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"servers": plexServerChoices()})
}

// instMgmtHandleMediaServerLibraries — POST /api/instances/media-server/libraries.
// Asks the server what libraries it has right now, so the picker offers real
// ones rather than ids typed from memory.
func instMgmtHandleMediaServerLibraries(w http.ResponseWriter, r *http.Request) {
	var body instMgmtBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	serviceType := body.ServiceType
	if body.ID != "" {
		existing := instMgmtResolve(body.ID)
		if existing == nil {
			writeErr(w, http.StatusNotFound, "instance not found")
			return
		}
		serviceType = existing.ServiceType
	}
	if !isMediaServerType(serviceType) {
		writeErr(w, http.StatusBadRequest, instMgmtMediaServerEnumError)
		return
	}
	if serviceType == servicePlex {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"server_name": plexDemoServer,
			"version":     "1.41.3.9314",
			"libraries":   plexDemoLibraries,
		})
		return
	}
	name, version := "Jellyfin", "10.10.7"
	prefix := "jf"
	if serviceType == serviceEmby {
		name, version, prefix = "Emby", "4.9.5.0", "emby"
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"server_name": name + " Demo",
		"version":     version,
		"libraries":   append(demoVideoLibraries(serviceType), plexLibrary{ID: prefix + "-lib-books", Name: "Books", Type: "books"}),
	})
}

// ─── Instance-centric assignment endpoints ─────────────

// The assignment editor changes only the named users. It never treats a
// filtered list as a replacement set, and clearing access also clears a
// preference that pointed at the removed instance.
func instMgmtHandleAssignments(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "instanceID")
	inst := instMgmtResolve(id)
	if inst == nil || !instMgmtIsArrType(inst.ServiceType) {
		writeErr(w, http.StatusBadRequest, "select existing users and an automation instance")
		return
	}
	if r.Method == http.MethodPatch {
		reqRoutingMu.Lock()
		defer reqRoutingMu.Unlock()
		var body struct {
			Action  string `json:"action"`
			UserIDs []int  `json:"user_ids"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body) != nil ||
			(body.Action != "add" && body.Action != "remove") || len(body.UserIDs) == 0 {
			writeErr(w, http.StatusBadRequest, "provide add or remove and selected user_ids")
			return
		}
		stateMu.Lock()
		for _, uid := range body.UserIDs {
			if demoUsers[uid] == nil {
				stateMu.Unlock()
				writeErr(w, http.StatusBadRequest, "select existing users and an automation instance")
				return
			}
		}
		for _, uid := range body.UserIDs {
			u := demoUsers[uid]
			ids := u.InstanceGrants[inst.ServiceType]
			kept := make([]string, 0, len(ids)+1)
			for _, granted := range ids {
				if granted != id {
					kept = append(kept, granted)
				}
			}
			if body.Action == "add" {
				kept = append(kept, id)
			} else if u.DefaultInstances[inst.ServiceType] == id {
				delete(u.DefaultInstances, inst.ServiceType)
			}
			u.InstanceGrants[inst.ServiceType] = kept
		}
		stateMu.Unlock()
		for _, uid := range body.UserIDs {
			wsToUser(uid, "media_availability_changed", map[string]any{})
		}
	}
	rows := []map[string]any{}
	for _, u := range allUsers() {
		assigned := false
		for _, granted := range grantedInstanceIDs(u, inst.ServiceType) {
			if granted == id {
				assigned = true
				break
			}
		}
		preferred := ""
		withUser(u.ID, func(uu *DemoUser) { preferred = uu.DefaultInstances[inst.ServiceType] })
		rows = append(rows, map[string]any{
			"user_id": u.ID, "assigned": assigned,
			"preferred_instance_id": preferred,
			"effective_default_id":  effectiveInstanceIDFor(u, inst.ServiceType),
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["user_id"].(int) < rows[j]["user_id"].(int) })
	writeJSON(w, http.StatusOK, rows)
}

// ─── Instance-centric grant endpoints ───────────────────

// instMgmtHandleGetGrantUsers — GET /api/instances/{id}/grant-users. Every
// grant row for this instance's SERVICE TYPE (siblings included), so the
// editor can show who is on which library. Both keys are hard-required by the
// app — a null in either blanks the assignment section.
func instMgmtHandleGetGrantUsers(w http.ResponseWriter, r *http.Request) {
	inst := instMgmtResolve(chi.URLParam(r, "instanceID"))
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	writeJSON(w, http.StatusOK, instMgmtGrantRowsJSON(inst.ServiceType))
}

func instMgmtGrantRowsJSON(serviceType string) []map[string]any {
	out := []map[string]any{}
	for _, row := range instanceGrantRows(serviceType) {
		out = append(out, map[string]any{
			"user_id":     row.UserID,
			"instance_id": row.InstanceID,
		})
	}
	return out
}

// instMgmtHandlePutGrantUsers — PUT /api/instances/{id}/grant-users. An exact
// set for THIS instance: listed users gain the grant, unlisted users lose it.
// Siblings are untouched, which is the whole difference from the pin endpoint
// next door — granting a library never moves anyone off another one.
func instMgmtHandlePutGrantUsers(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	id := chi.URLParam(r, "instanceID")
	inst := instMgmtResolve(id)
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	if !uaGrantableServiceTypes[inst.ServiceType] {
		writeErr(w, http.StatusBadRequest,
			fmt.Sprintf("service_type %s does not support grants", inst.ServiceType))
		return
	}
	var req struct {
		UserIDs []int `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := setInstanceGrantUsers(id, req.UserIDs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	demoAvailabilityChanged()
	writeJSON(w, http.StatusOK, instMgmtGrantRowsJSON(inst.ServiceType))
}

// ─── Per-user pin endpoints ─────────────────────────────

type instMgmtPin struct {
	UserID     int    `json:"user_id"`
	InstanceID string `json:"instance_id"`
}

// instMgmtPinsForType lists every per-user pin for a service type (users may
// be pinned to sibling instances), user_id ascending. Never nil.
func instMgmtPinsForType(serviceType string) []instMgmtPin {
	pins := []instMgmtPin{}
	for _, u := range allUsers() {
		var pinned string
		withUser(u.ID, func(uu *DemoUser) { pinned = uu.DefaultInstances[serviceType] })
		if pinned != "" {
			pins = append(pins, instMgmtPin{UserID: u.ID, InstanceID: pinned})
		}
	}
	sort.Slice(pins, func(a, b int) bool { return pins[a].UserID < pins[b].UserID })
	return pins
}

func instMgmtHandleGetUsers(w http.ResponseWriter, r *http.Request) {
	inst := instMgmtResolve(chi.URLParam(r, "instanceID"))
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	writeJSON(w, http.StatusOK, instMgmtPinsForType(inst.ServiceType))
}

func instMgmtHandlePutUsers(w http.ResponseWriter, r *http.Request) {
	inst := instMgmtResolve(chi.URLParam(r, "instanceID"))
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	var body struct {
		UserIDs []int `json:"user_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	for _, uid := range body.UserIDs {
		u := userByID(uid)
		if u == nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("unknown user id: %d", uid))
			return
		}
		if u.Role != roleAdmin {
			assigned := false
			for _, granted := range grantedInstanceIDs(u, inst.ServiceType) {
				if granted == inst.ID {
					assigned = true
					break
				}
			}
			if !assigned {
				writeErr(w, http.StatusBadRequest, "assign this instance before choosing it as a preference")
				return
			}
		}
	}
	listed := map[int]bool{}
	for _, uid := range body.UserIDs {
		listed[uid] = true
	}
	// Exact-set semantics: listed users are pinned here (moved off siblings);
	// users previously pinned to THIS instance but absent use automatic routing.
	serviceType, instID := inst.ServiceType, inst.ID
	for _, u := range allUsers() {
		withUser(u.ID, func(uu *DemoUser) {
			if listed[uu.ID] {
				uu.DefaultInstances[serviceType] = instID
			} else if uu.DefaultInstances[serviceType] == instID {
				delete(uu.DefaultInstances, serviceType)
			}
		})
	}
	writeJSON(w, http.StatusOK, instMgmtPinsForType(serviceType))
}

// ─── Webhook stub ───────────────────────────────────────

func instMgmtHandleWebhook(w http.ResponseWriter, r *http.Request) {
	inst := instMgmtResolve(chi.URLParam(r, "instanceID"))
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	if !instMgmtIsArrType(inst.ServiceType) {
		writeErr(w, http.StatusBadRequest, "webhooks are supported only for radarr, sonarr, chaptarr, and lidarr")
		return
	}
	instMgmtMu.Lock()
	action := "created"
	if instMgmtWebhookSet[inst.ID] {
		action = "updated"
	}
	instMgmtWebhookSet[inst.ID] = true
	instMgmtMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "configured", "action": action})
}

// instMgmtHandleWebhookStatus answers the live instant-updates state. The real
// server derives this from the arr's Connect list on every call; the demo's
// arr instances were "created" by this server, which auto-installs the
// webhook, so they always read ok.
func instMgmtHandleWebhookStatus(w http.ResponseWriter, r *http.Request) {
	inst := instMgmtResolve(chi.URLParam(r, "instanceID"))
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	if !instMgmtIsArrType(inst.ServiceType) {
		writeJSON(w, http.StatusOK, map[string]any{
			"supported": false, "configured": false, "state": "unsupported",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"supported": true, "configured": true, "state": "ok",
	})
}

// ─── Arr-proxy dispatcher ───────────────────────────────

// instMgmtHandleProxy authorizes and dispatches ANY /api/instances/{id}/*
// request to the per-service fake (handleRadarrProxy / handleSonarrProxy /
// handleChaptarrProxy — contract §7). The non-admin GET-only allowlist and
// effective-instance binding are enforced here so the fakes can assume
// authorization is done.
func instMgmtHandleProxy(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodConnect, http.MethodTrace, "TRACK":
		writeErr(w, http.StatusMethodNotAllowed, "proxy method is not supported")
		return
	}
	id := chi.URLParam(r, "instanceID")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "instance ID required")
		return
	}
	inst := instMgmtResolve(id)
	if inst == nil {
		writeErr(w, http.StatusNotFound, "instance not found")
		return
	}
	u := userFrom(r)
	isAdmin := u != nil && u.Role == roleAdmin
	rest := chi.URLParam(r, "*")

	if !isAdmin {
		// Regular users: GET only, arr services only, effective instance
		// only, exact read allowlist. Everything else is permission denied.
		if !instMgmtIsArrType(inst.ServiceType) || r.Method != http.MethodGet {
			writeErr(w, http.StatusForbidden, "permission denied")
			return
		}
		// Grants are additive, so a requester can legitimately read more than
		// one library of a type. Bind to what they can SEE, not to the single
		// effective default — otherwise the sibling a Library chip points at
		// answers 403 the moment they select it.
		if !userCanSeeInstance(u, inst.ID) {
			writeErr(w, http.StatusForbidden, "permission denied")
			return
		}
		if !instMgmtProxyAllowed(inst.ServiceType, rest) {
			writeErr(w, http.StatusForbidden, "permission denied")
			return
		}
	}

	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Pragma", "no-cache")

	switch inst.ServiceType {
	case serviceRadarr:
		handleRadarrProxy(w, r, inst, isAdmin, rest)
	case serviceSonarr:
		handleSonarrProxy(w, r, inst, isAdmin, rest)
	case serviceChaptarr:
		handleChaptarrProxy(w, r, inst, isAdmin, rest)
	case serviceLidarr:
		handleLidarrProxy(w, r, inst, isAdmin, rest)
	default:
		// Download clients, the watch-history providers, and the media servers
		// have no fake upstream behind the raw proxy: the app talks to
		// /api/downloads, /api/watch-history, and /api/media-servers instead.
		writeErr(w, http.StatusBadGateway, "could not reach server: connection refused")
	}
}

// instMgmtProxyAllowed implements the non-admin read allowlist
// (srv-instances §2 + contract §7). rest is the path after
// /api/instances/{id}/ (e.g. "api/v3/movie").
func instMgmtProxyAllowed(serviceType, rest string) bool {
	if strings.Contains(rest, "%") || strings.Contains(rest, "\\") {
		return false
	}
	segs := strings.Split(rest, "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return false
		}
	}
	version := "v3"
	if serviceType == serviceChaptarr || serviceType == serviceLidarr {
		version = "v1"
	}
	if len(segs) < 3 || segs[0] != "api" || segs[1] != version {
		return false
	}
	tail := segs[2:]
	isID := func(s string) bool {
		n, err := strconv.Atoi(s)
		return err == nil && n > 0
	}
	switch serviceType {
	case serviceRadarr:
		switch len(tail) {
		case 1:
			switch tail[0] {
			case "movie", "calendar", "queue", "history":
				return true
			}
		case 2:
			if tail[0] == "movie" && isID(tail[1]) {
				return true
			}
			if tail[0] == "wanted" && (tail[1] == "missing" || tail[1] == "cutoff") {
				return true
			}
		}
	case serviceSonarr:
		switch len(tail) {
		case 1:
			switch tail[0] {
			case "series", "episode", "calendar", "queue", "history":
				return true
			}
		case 2:
			if (tail[0] == "series" || tail[0] == "episode") && isID(tail[1]) {
				return true
			}
			if tail[0] == "wanted" && (tail[1] == "missing" || tail[1] == "cutoff") {
				return true
			}
		}
	case serviceChaptarr:
		if tail[0] == "MediaCover" {
			// MediaCover/Books/{id}/<file...> — book covers.
			if len(tail) >= 4 && tail[1] == "Books" && isID(tail[2]) {
				return true
			}
			// MediaCover/{id}/<file...> — author covers. Chaptarr has no
			// Authors/ subtree, so an author's images hang off the bare id.
			return len(tail) >= 3 && isID(tail[1])
		}
		switch len(tail) {
		case 1:
			switch tail[0] {
			case "author", "book", "bookfile", "calendar", "queue", "history":
				return true
			}
		case 2:
			if (tail[0] == "author" || tail[0] == "book" || tail[0] == "bookfile") && isID(tail[1]) {
				return true
			}
			if (tail[0] == "book" || tail[0] == "author") && tail[1] == "lookup" {
				return true
			}
			if tail[0] == "wanted" && (tail[1] == "missing" || tail[1] == "cutoff") {
				return true
			}
		}
	case serviceLidarr:
		// Mirrors auth/arr_proxy.go: artwork only under the lowercase API-prefixed
		// mediacover path (the Lidarr root MediaCover/Albums form is rejected).
		if tail[0] == "mediacover" {
			return len(tail) >= 4 && (tail[1] == "artist" || tail[1] == "album") && isID(tail[2])
		}
		switch len(tail) {
		case 1:
			switch tail[0] {
			case "artist", "album", "track", "trackfile", "calendar", "queue", "history":
				return true
			}
		case 2:
			if (tail[0] == "artist" || tail[0] == "album" || tail[0] == "track" || tail[0] == "trackfile") && isID(tail[1]) {
				return true
			}
			if (tail[0] == "artist" || tail[0] == "album") && tail[1] == "lookup" {
				return true
			}
			if tail[0] == "wanted" && (tail[1] == "missing" || tail[1] == "cutoff") {
				return true
			}
		}
	}
	return false
}

// registerArrWebhooks mounts the arr webhook receiver on the PUBLIC router:
// no session, because a real Radarr/Sonarr/Chaptarr/Lidarr presents the
// server-only per-instance credential in Basic Auth instead. Nothing in the
// demo posts here — the fake arrs push their events straight onto the
// WebSocket hub — but the route exists so an admin who pastes a callback URL
// into a real arr gets the refusal a real server would give, not a 404 that
// reads like a missing feature.
func registerArrWebhooks(r chi.Router) {
	r.Post("/webhooks/arr/{instanceID}", instMgmtHandleArrWebhook)
}

// instMgmtHandleArrWebhook answers the arr webhook receiver. The demo stores
// no callback credential, so every delivery is refused for the same reason a
// real server refuses one with the wrong token.
func instMgmtHandleArrWebhook(w http.ResponseWriter, r *http.Request) {
	inst := instanceByID(chi.URLParam(r, "instanceID"))
	if inst == nil || !instMgmtIsArrType(inst.ServiceType) {
		writeErr(w, http.StatusNotFound, "unknown instance")
		return
	}
	writeErr(w, http.StatusUnauthorized, "invalid token")
}
