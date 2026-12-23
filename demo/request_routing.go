package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
)

// Serialize intake, approval and policy writes through validation and commit.
// The request log and live simulation remain protected by reqMu.
var reqRoutingMu sync.Mutex

type reqLibraryUser struct {
	UserID     int
	InstanceID string
}

type reqFolderPolicy struct {
	Scope      string
	Choose     bool
	Allowed    []string
	Generation uint64
	Revision   uint64
}

type reqFolderDefault struct {
	Folder     string
	Generation uint64
}

var (
	reqAllowedProfiles = map[reqLibraryUser][]int{
		{2, instRadarr4K}:    {2},
		{2, instSonarrAnime}: {2},
	}
	reqFolderPolicies = map[reqLibraryUser]reqFolderPolicy{
		{2, instRadarr4K}:    {Scope: "all", Choose: true, Revision: 1},
		{2, instSonarrAnime}: {Scope: "all", Choose: true, Revision: 1},
	}
	reqFolderDefaults = map[string]reqFolderDefault{}
)

func reqService(mediaType string) string {
	if mediaType == mediaTypeTV {
		return serviceSonarr
	}
	return serviceRadarr
}

func reqDefaultLibrary(mediaType string) string {
	if mediaType == mediaTypeTV {
		return instSonarr
	}
	return instRadarr
}

func reqProfiles(service string) []reqQualityProfile {
	if service == serviceSonarr {
		return reqSonarrProfiles
	}
	return reqRadarrProfiles
}

func reqProfileExists(service string, id int) bool {
	return slices.ContainsFunc(reqProfiles(service), func(p reqQualityProfile) bool { return p.ID == id })
}

func reqFolders(inst *DemoInstance) []string {
	switch inst.ID {
	case instRadarr4K:
		return []string{"/movies-4k", "/movies-4k-restorations", "/movies-4k-archive"}
	case instSonarrAnime:
		return []string{"/anime", "/tv-anthologies", "/tv-archive"}
	}
	if inst.ServiceType == serviceSonarr {
		return []string{"/tv"}
	}
	return []string{"/movies"}
}

func reqRootFolderJSON(inst *DemoInstance) []map[string]any {
	folders := reqFolders(inst)
	out := make([]map[string]any, 0, len(folders))
	for i, folder := range folders {
		out = append(out, map[string]any{"id": i + 1, "path": folder, "accessible": true,
			"freeSpace": int64(3_500_000_000_000), "unmappedFolders": []any{}})
	}
	return out
}

type reqFolderSelection struct {
	DestinationKey        string `json:"destination_key"`
	DestinationRevision   string `json:"destination_revision"`
	ExistingTitleRevision string `json:"existing_title_revision"`
}

type reqSavedFolder struct {
	Original      string
	Effective     string
	Scope         string
	Chosen        bool
	Generation    uint64
	NativeID      int
	MatchRevision string
}

type reqFolderOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Path  string `json:"path,omitempty"`
}

type reqFolderView struct {
	Supported        bool              `json:"request_destinations"`
	Applicable       bool              `json:"destination_applicable"`
	Choose           bool              `json:"can_choose_destination"`
	InstanceID       string            `json:"destination_instance_id"`
	Revision         string            `json:"destination_revision,omitempty"`
	ExistingRevision string            `json:"existing_title_revision,omitempty"`
	Default          string            `json:"default_destination_key,omitempty"`
	Blocker          string            `json:"destination_blocker,omitempty"`
	Choices          []reqFolderOption `json:"destinations"`
	Original         map[string]any    `json:"original_destination,omitempty"`
	Effective        map[string]any    `json:"effective_destination,omitempty"`
}

type reqRoutingError struct {
	status int
	code   string
	text   string
}

var (
	reqInvalidFolder  = reqRoutingError{400, "invalid_destination", "Invalid destination selection."}
	reqFolderChanged  = reqRoutingError{409, "destination_changed", "The library or destination choices changed. Refresh and review the request again."}
	reqFolderMissing  = reqRoutingError{409, "destination_unavailable", "The saved destination is unavailable or no longer allowed. Review the destinations before continuing."}
	reqFolderDenied   = reqRoutingError{403, "destination_choice_forbidden", "You cannot choose a destination for this library."}
	reqFolderExisting = reqRoutingError{409, "destination_not_applicable", "This title already has a library location. A destination applies only to a new title."}
	reqProfileDenied  = reqRoutingError{409, "", "the selected quality profile is not allowed or no longer exists in this library"}
)

func (e reqRoutingError) write(w http.ResponseWriter) {
	if e.code == "" {
		writeErr(w, e.status, e.text)
		return
	}
	writeJSON(w, e.status, map[string]string{"error": e.text, "code": e.code})
}

func reqRevision(values ...any) string {
	data, _ := json.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func reqValidToken(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

// The folder API accepts only opaque keys. Reject path aliases and distinguish
// absent fields from null, duplicate, malformed, or unsupported selections.
func reqDecodeRouting(reader io.Reader, target any, mode string, optional bool) bool {
	dec := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return optional && err == io.EOF
	}
	if dec.Decode(new(json.RawMessage)) != io.EOF {
		return false
	}
	fields := json.NewDecoder(bytes.NewReader(raw))
	if first, err := fields.Token(); err != nil || first != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for fields.More() {
		token, err := fields.Token()
		if err != nil {
			return false
		}
		name := token.(string)
		var value json.RawMessage
		if fields.Decode(&value) != nil {
			return false
		}
		switch strings.ToLower(name) {
		case "destination_key", "destination_revision", "existing_title_revision":
			var key string
			if (mode != "intake" && (mode != "approval" || name == "existing_title_revision")) ||
				name != strings.ToLower(name) || seen[name] || json.Unmarshal(value, &key) != nil || !reqValidToken(key) {
				return false
			}
		case "policy_revision", "destination_scope", "allow_choice", "allowed_destination_keys", "default_destination_key":
			if mode != "settings" || name != strings.ToLower(name) || seen[name] {
				return false
			}
		case "rootfolderpath", "root_folder_path", "rootfolder", "root_folder", "rootfolderid", "root_folder_id", "path",
			"destination_path", "destination", "destinationkey", "destinationrevision", "destination_id", "destinationid", "destinationpath", "existingtitlerevision":
			return false
		}
		seen[name] = true
	}
	return json.Unmarshal(raw, target) == nil
}

type reqFolderConfig struct {
	inst    *DemoInstance
	userID  int
	policy  reqFolderPolicy
	def     reqFolderDefault
	folders []string
}

// Call with reqRoutingMu held.
func reqLoadFolders(inst *DemoInstance, userID int) reqFolderConfig {
	policy := reqFolderPolicies[reqLibraryUser{userID, inst.ID}]
	if policy.Scope == "" {
		policy.Scope = "default_only"
		policy.Generation = inst.RequestGeneration
	}
	return reqFolderConfig{inst, userID, policy, reqFolderDefaults[inst.ID], reqFolders(inst)}
}

func (c reqFolderConfig) key(folder string) string {
	return reqRevision("folder", c.inst.ID, c.inst.RequestGeneration, folder)
}

func (c reqFolderConfig) revision(purpose string, binding ...any) string {
	return reqRevision(purpose, c.userID, c.inst.ID, c.inst.RequestGeneration, c.policy, c.def, c.folders, binding)
}

func (c reqFolderConfig) eligible() []string {
	if c.policy.Generation != c.inst.RequestGeneration {
		return nil
	}
	if c.policy.Scope != "restricted" {
		return c.folders
	}
	allowed := []string{}
	for _, folder := range c.folders {
		if slices.Contains(c.policy.Allowed, folder) {
			allowed = append(allowed, folder)
		}
	}
	return allowed
}

func (c reqFolderConfig) automatic() string {
	eligible := c.eligible()
	if c.def.Folder != "" {
		if c.def.Generation != c.inst.RequestGeneration || !slices.Contains(c.folders, c.def.Folder) {
			return ""
		}
		if slices.Contains(eligible, c.def.Folder) {
			return c.def.Folder
		}
		if len(eligible) > 0 {
			return slices.Min(eligible)
		}
	}
	if len(eligible) > 0 {
		return eligible[0]
	}
	return ""
}

func (c reqFolderConfig) option(folder string, paths bool) reqFolderOption {
	out := reqFolderOption{Key: c.key(folder), Label: path.Base(folder)}
	if paths {
		out.Path = folder
	}
	return out
}

func (c reqFolderConfig) choices(folders []string, paths bool) []reqFolderOption {
	out := make([]reqFolderOption, 0, len(folders))
	for _, folder := range folders {
		out = append(out, c.option(folder, paths))
	}
	return out
}

func (c reqFolderConfig) candidate(key string, folders []string) string {
	for _, folder := range folders {
		if c.key(folder) == key {
			return folder
		}
	}
	return ""
}

func (c reqFolderConfig) titleView(tmdbID, nativeID int, match string) reqFolderView {
	view := reqFolderView{Supported: true, InstanceID: c.inst.ID, Choices: []reqFolderOption{}}
	if nativeID != 0 {
		view.ExistingRevision = reqRevision("existing-title", c.userID, c.inst.ID, c.inst.RequestGeneration, tmdbID, nativeID, match)
		return view
	}
	if tmdbID == 0 {
		return view
	}
	view.Applicable = true
	view.Revision = c.revision("request", tmdbID, match)
	if folder := c.automatic(); folder != "" {
		view.Default = c.key(folder)
	} else {
		view.Blocker = reqFolderMissing.text
	}
	view.Choose = c.policy.Choose && len(c.eligible()) > 0
	if view.Choose {
		view.Choices = c.choices(c.eligible(), false)
	}
	return view
}

func (c reqFolderConfig) selectFolder(selection reqFolderSelection, tmdbID, nativeID int, match string) (reqSavedFolder, *reqRoutingError) {
	view := c.titleView(tmdbID, nativeID, match)
	saved := reqSavedFolder{Generation: c.inst.RequestGeneration, NativeID: nativeID, MatchRevision: match}
	if selection.ExistingTitleRevision != "" && (selection.ExistingTitleRevision != view.ExistingRevision ||
		selection.DestinationKey != "" || selection.DestinationRevision != "") {
		return saved, &reqFolderChanged
	}
	if nativeID != 0 {
		if selection.DestinationKey != "" || selection.DestinationRevision != "" {
			return saved, &reqFolderExisting
		}
		return saved, nil
	}
	if selection.DestinationKey != "" && selection.DestinationRevision == "" {
		return saved, &reqInvalidFolder
	}
	if selection.DestinationKey != "" && !c.policy.Choose {
		return saved, &reqFolderDenied
	}
	if selection.DestinationRevision != "" && selection.DestinationRevision != view.Revision {
		return saved, &reqFolderChanged
	}
	folder := c.automatic()
	if selection.DestinationKey != "" {
		folder = c.candidate(selection.DestinationKey, c.eligible())
		saved.Chosen = true
	}
	if folder == "" {
		return saved, &reqFolderMissing
	}
	saved.Original, saved.Effective, saved.Scope = folder, folder, c.policy.Scope
	return saved, nil
}

func reqFolderSummary(folder string) map[string]any {
	if folder == "" {
		return nil
	}
	return map[string]any{"label": path.Base(folder), "path": folder}
}

func reqAdminFolderFields(out map[string]any, row reqLogRow) {
	if row.Folder.Original != "" {
		out["original_destination"] = reqFolderSummary(row.Folder.Original)
		out["effective_destination"] = reqFolderSummary(row.Folder.Effective)
	}
	demoRequestIntent(out, row)
}

func demoRequestIntent(out map[string]any, row reqLogRow) {
	if row.RequestMode != "" {
		out["request_mode"] = row.RequestMode
	}
	if row.EpisodeScope != nil {
		out["request_scope"] = row.EpisodeScope
	}
	if row.MediaType == mediaTypeTV && row.Folder != (reqSavedFolder{}) {
		out["source_seasons"] = reqRowSeasons(&row)
	}
}

func (c reqFolderConfig) review(row reqLogRow, nativeID int, match string) reqFolderView {
	out := reqFolderView{Supported: true, InstanceID: c.inst.ID, Choices: []reqFolderOption{}}
	saved := row.Folder
	out.Applicable = nativeID == 0
	if saved != (reqSavedFolder{}) && (saved.Generation != c.inst.RequestGeneration || saved.NativeID != nativeID || saved.MatchRevision != match) {
		out.Blocker = reqFolderChanged.text
	}
	if !out.Applicable {
		return out
	}
	out.Revision = c.revision("approval", row.ID, saved, nativeID, match)
	if c.policy.Scope != "default_only" {
		out.Choices = c.choices(c.eligible(), true)
		out.Choose = len(out.Choices) > 0
	}
	if saved.Original == "" {
		if folder := c.automatic(); folder != "" {
			out.Default = c.key(folder)
		} else if out.Blocker == "" {
			out.Blocker = reqFolderMissing.text
		}
		return out
	}
	out.Original = reqFolderSummary(saved.Original)
	out.Original["available"] = out.Blocker == "" && c.savedFolderAllowed(saved, saved.Original)
	out.Effective = reqFolderSummary(saved.Effective)
	valid := c.savedFolderAllowed(saved, saved.Effective)
	out.Effective["available"] = valid && out.Blocker == ""
	if valid {
		out.Default = c.key(saved.Effective)
	} else if out.Blocker == "" {
		out.Blocker = reqFolderMissing.text
	}
	return out
}

func (c reqFolderConfig) savedFolderAllowed(saved reqSavedFolder, folder string) bool {
	if !slices.Contains(c.eligible(), folder) || (saved.Chosen && !c.policy.Choose) {
		return false
	}
	return c.policy.Scope != "default_only" || (saved.Scope == "default_only" && folder == c.automatic())
}

func reqRoutingEditor(w http.ResponseWriter, r *http.Request) (*DemoInstance, int, bool) {
	inst := instanceByID(chi.URLParam(r, "instanceID"))
	service := chi.URLParam(r, "service")
	if inst == nil || inst.ServiceType != service || (service != serviceRadarr && service != serviceSonarr) {
		writeErr(w, http.StatusBadRequest, "invalid library")
		return nil, 0, false
	}
	userID := 0
	if raw := chi.URLParam(r, "userID"); raw != "" {
		userID, _ = strconv.Atoi(raw)
		u := userByID(userID)
		if u == nil || !userAssignedInstance(u, inst.ID) {
			writeErr(w, http.StatusForbidden, "library is not assigned to this user")
			return nil, 0, false
		}
	}
	return inst, userID, true
}

func reqProfileSettingsHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	inst, userID, ok := reqRoutingEditor(w, r)
	if !ok {
		return
	}
	key := reqLibraryUser{userID, inst.ID}
	profiles := reqProfiles(inst.ServiceType)
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{
			"profiles": profiles, "allowed_profile_ids": append([]int{}, reqAllowedProfiles[key]...),
		})
		return
	}
	var input struct {
		IDs *[]int `json:"allowed_profile_ids"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil || input.IDs == nil {
		writeErr(w, http.StatusBadRequest, "allowed_profile_ids is required")
		return
	}
	for _, id := range *input.IDs {
		if !reqProfileExists(inst.ServiceType, id) {
			reqProfileDenied.write(w)
			return
		}
	}
	slices.Sort(*input.IDs)
	reqAllowedProfiles[key] = slices.Compact(*input.IDs)
	w.WriteHeader(http.StatusNoContent)
}

func reqFolderSettingsHandler(w http.ResponseWriter, r *http.Request) {
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	inst, userID, ok := reqRoutingEditor(w, r)
	if !ok {
		return
	}
	cfg := reqLoadFolders(inst, userID)
	revision := cfg.revision("editor")
	if r.Method == http.MethodGet {
		out := struct {
			reqFolderView
			Scope string           `json:"destination_scope,omitempty"`
			Saved []map[string]any `json:"saved_destinations,omitempty"`
			Def   map[string]any   `json:"configured_default,omitempty"`
		}{reqFolderView: reqFolderView{Supported: true, Applicable: true, InstanceID: inst.ID,
			Revision: revision, Choices: cfg.choices(cfg.folders, true), Choose: cfg.policy.Choose}}
		if folder := cfg.automatic(); folder != "" {
			out.Default = cfg.key(folder)
		} else {
			out.Blocker = reqFolderMissing.text
		}
		if userID != 0 {
			out.Scope = cfg.policy.Scope
			for _, folder := range cfg.policy.Allowed {
				out.Saved = append(out.Saved, cfg.editorFolder(folder, cfg.policy.Generation))
			}
		}
		if cfg.def.Folder != "" {
			out.Def = cfg.editorFolder(cfg.def.Folder, cfg.def.Generation)
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var input struct {
		Revision string          `json:"policy_revision"`
		Default  json.RawMessage `json:"default_destination_key"`
		Scope    string          `json:"destination_scope"`
		Choose   *bool           `json:"allow_choice"`
		Allowed  json.RawMessage `json:"allowed_destination_keys"`
	}
	if !reqDecodeRouting(r.Body, &input, "settings", false) || !reqValidToken(input.Revision) {
		reqInvalidFolder.write(w)
		return
	}
	if revision != input.Revision {
		reqFolderChanged.write(w)
		return
	}
	if userID == 0 {
		if input.Default == nil || input.Scope != "" || input.Choose != nil || input.Allowed != nil {
			reqInvalidFolder.write(w)
			return
		}
		if string(input.Default) == "null" {
			delete(reqFolderDefaults, inst.ID)
		} else {
			var key string
			if json.Unmarshal(input.Default, &key) != nil || !reqValidToken(key) {
				reqInvalidFolder.write(w)
				return
			}
			folder := cfg.candidate(key, cfg.folders)
			if folder == "" {
				reqFolderMissing.write(w)
				return
			}
			reqFolderDefaults[inst.ID] = reqFolderDefault{folder, inst.RequestGeneration}
		}
	} else {
		if input.Choose == nil || input.Default != nil {
			reqInvalidFolder.write(w)
			return
		}
		policy := reqFolderPolicy{Scope: input.Scope, Choose: *input.Choose, Generation: inst.RequestGeneration, Revision: cfg.policy.Revision + 1}
		switch policy.Scope {
		case "all", "default_only":
			if input.Allowed != nil || (policy.Scope == "default_only" && policy.Choose) {
				reqInvalidFolder.write(w)
				return
			}
		case "restricted":
			if input.Allowed == nil && cfg.policy.Scope == "restricted" {
				policy.Allowed, policy.Generation = cfg.policy.Allowed, cfg.policy.Generation
				break
			}
			var keys []string
			if json.Unmarshal(input.Allowed, &keys) != nil || len(keys) == 0 {
				reqInvalidFolder.write(w)
				return
			}
			for _, key := range keys {
				if !reqValidToken(key) {
					reqInvalidFolder.write(w)
					return
				}
				folder := cfg.candidate(key, cfg.folders)
				if folder == "" {
					reqFolderMissing.write(w)
					return
				}
				policy.Allowed = append(policy.Allowed, folder)
			}
			slices.Sort(policy.Allowed)
			policy.Allowed = slices.Compact(policy.Allowed)
		default:
			reqInvalidFolder.write(w)
			return
		}
		reqFolderPolicies[reqLibraryUser{userID, inst.ID}] = policy
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c reqFolderConfig) editorFolder(folder string, generation uint64) map[string]any {
	option := c.option(folder, true)
	return map[string]any{"key": option.Key, "label": option.Label, "path": option.Path,
		"available": generation == c.inst.RequestGeneration && slices.Contains(c.folders, folder)}
}
