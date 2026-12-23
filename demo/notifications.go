// notifications.go — per-user notification preferences, push-token
// registration, and the self test push. Any signed-in user; no admin gate.
// Spec: srv-realtime.md §2, app-admin.md §13.
package main

import (
	"encoding/json"
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5"
)

// notifPrefsRow is the flat preferences object (Go push.Prefs JSON tags).
// Field order matches the real server's serialization, and PUT is a full-row
// replace, so every key the app can toggle must be here or the toggle
// silently reverts on reload. The agent_autoapproval_paused and
// profile_change_pending categories deliberately share the
// agent_action_pending preference and never appear in this JSON.
// media_server_access replaced the old plex_invite_sent spelling when
// Jellyfin, Emby, and Audiobookshelf joined Plex under one switch; the server
// emits only the new key, so the demo does too.
type notifPrefsRow struct {
	PushEnabled         bool `json:"push_enabled"`
	RequesterOnly       bool `json:"requester_only"`
	RequestAutoApproved bool `json:"request_auto_approved"`
	RequestDecision     bool `json:"request_decision"`
	RequestPending      bool `json:"request_pending"`
	NewMovie            bool `json:"new_movie"`
	NewEpisode          bool `json:"new_episode"`
	NewBook             bool `json:"new_book"`
	NewMusic            bool `json:"new_music"`
	IssueCreated        bool `json:"issue_created"`
	AgentActionPending  bool `json:"agent_action_pending"`
	PlexAccessRequest   bool `json:"plex_access_request"`
	MediaServerAccess   bool `json:"media_server_access"`
	IssueReportUpdate   bool `json:"issue_report_update"`
	AgentDigest         bool `json:"agent_digest"`
	ContentUpgraded     bool `json:"content_upgraded"`
}

// notifDefaultPrefs — request_decision, request_auto_approved, and
// content_upgraded off, the master and everything else on
// (push.defaultPrefs).
func notifDefaultPrefs() notifPrefsRow {
	return notifPrefsRow{
		PushEnabled:         true,
		RequestAutoApproved: false,
		RequestDecision:     false,
		RequestPending:      true,
		NewMovie:            true,
		NewEpisode:          true,
		NewBook:             true,
		NewMusic:            true,
		IssueCreated:        true,
		AgentActionPending:  true,
		PlexAccessRequest:   true,
		MediaServerAccess:   true,
		IssueReportUpdate:   true,
		AgentDigest:         true,
		ContentUpgraded:     false,
	}
}

// notifPushTokenRec is one registered push token (device id keyed).
type notifPushTokenRec struct {
	UserID   int
	Platform string
}

var (
	notifMu         sync.Mutex
	notifPrefsStore = map[int]notifPrefsRow{}        // user id -> stored prefs row
	notifPushTokens = map[string]notifPushTokenRec{} // device id -> token rec
)

// registerNotifications mounts the notification-preference and push-token
// surface on the authenticated /api router.
func registerNotifications(r chi.Router) {
	r.Get("/notifications/preferences", notifPrefsGetHandler)
	r.Put("/notifications/preferences", notifPrefsPutHandler)
	r.Post("/notifications/test", notifTestHandler)
	r.Post("/devices/push-token", notifPushTokenRegisterHandler)
	r.Delete("/devices/push-token/{deviceID}", notifPushTokenDeleteHandler)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		r.MethodFunc(method, "/devices/push-registration", notifRegistration)
	}
}

// notifPrefsGetHandler — GET /api/notifications/preferences. A user with no
// stored row gets the defaults.
func notifPrefsGetHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	notifMu.Lock()
	row := notifPrefsLocked(u.ID)
	notifMu.Unlock()
	notifWritePreferences(w, row)
}

// PUT replaces legacy categories and preserves newer choices omitted by old
// clients. The server policy is read-only here.
func notifPrefsPutHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var body struct {
		notifPrefsRow
		PushEnabled         *bool `json:"push_enabled"`
		RequesterOnly       *bool `json:"requester_only"`
		RequestAutoApproved *bool `json:"request_auto_approved"`
		MediaServerAccess   *bool `json:"media_server_access"`
		PlexInviteSent      *bool `json:"plex_invite_sent"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	notifMu.Lock()
	old := notifPrefsLocked(u.ID)
	row := body.notifPrefsRow
	if body.MediaServerAccess == nil {
		body.MediaServerAccess = body.PlexInviteSent
	}
	row.PushEnabled = notifOptionalBool(body.PushEnabled, old.PushEnabled)
	row.RequesterOnly = notifOptionalBool(body.RequesterOnly, old.RequesterOnly)
	row.RequestAutoApproved = notifOptionalBool(body.RequestAutoApproved, old.RequestAutoApproved)
	row.MediaServerAccess = notifOptionalBool(body.MediaServerAccess, old.MediaServerAccess)
	notifPrefsStore[u.ID] = row
	notifMu.Unlock()
	notifWritePreferences(w, row)
}

func notifOptionalBool(value *bool, previous bool) bool {
	if value == nil {
		return previous
	}
	return *value
}

func notifWritePreferences(w http.ResponseWriter, row notifPrefsRow) {
	admsMu.Lock()
	policy := admsPushPolicyView()
	admsMu.Unlock()
	writeJSON(w, http.StatusOK, struct {
		notifPrefsRow
		ServerPolicy   map[string]any `json:"server_policy"`
		PlexInviteSent bool           `json:"plex_invite_sent"`
	}{row, policy, row.MediaServerAccess})
}

func notifPrefsLocked(userID int) notifPrefsRow {
	if row, ok := notifPrefsStore[userID]; ok {
		return row
	}
	return notifDefaultPrefs()
}

func notifTestHandler(w http.ResponseWriter, r *http.Request) {
	notifTestUser(w, userFrom(r).ID)
}

// notifDeviceOwnedBy reports whether deviceID is a live (non-revoked) device
// owned by userID. Scans the shared device list via its accessor — domain
// files never touch stateMu directly.
func notifDeviceOwnedBy(deviceID string, userID int) bool {
	for _, row := range devicesJSON() {
		if row["id"] == deviceID && row["user_id"] == userID {
			return true
		}
	}
	return false
}

// notifPushTokenRegisterHandler — POST /api/devices/push-token. Registers
// this device's APNs token; upsert keyed on device_id. The device must be an
// existing, non-revoked device owned by the caller.
func notifPushTokenRegisterHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var req struct {
		DeviceID  string `json:"device_id"`
		APNSToken string `json:"apns_token"`
		Platform  string `json:"platform"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.DeviceID == "" || req.APNSToken == "" {
		writeErr(w, http.StatusBadRequest, "device_id and apns_token required")
		return
	}
	if req.Platform == "" {
		req.Platform = "ios"
	}
	if req.Platform != "ios" && req.Platform != "android" || len(req.APNSToken) > 4096 {
		writeErr(w, http.StatusBadRequest, "invalid push token registration")
		return
	}
	deviceID, _ := r.Context().Value(ctxDeviceKey{}).(string)
	if req.DeviceID != deviceID || !notifDeviceOwnedBy(req.DeviceID, u.ID) {
		writeErr(w, http.StatusForbidden, "device not found")
		return
	}
	notifMu.Lock()
	defer notifMu.Unlock()
	if !notifMastersLocked(w, u.ID) {
		return
	}
	if notifRegistrations[deviceID].Managed {
		writeErr(w, http.StatusConflict, "device has a managed registration")
		return
	}
	notifPushTokens[req.DeviceID] = notifPushTokenRec{
		UserID: u.ID, Platform: req.Platform,
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

// notifPushTokenDeleteHandler — DELETE /api/devices/push-token/{deviceID}.
// Ownership-checked delete; 404 when no row matches (deviceID, caller).
func notifPushTokenDeleteHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	deviceID := chi.URLParam(r, "deviceID")
	current, _ := r.Context().Value(ctxDeviceKey{}).(string)
	if current != deviceID || !notifDeviceOwnedBy(deviceID, u.ID) {
		writeErr(w, http.StatusForbidden, "current device required")
		return
	}
	notifMu.Lock()
	rec, ok := notifPushTokens[deviceID]
	if ok && rec.UserID == u.ID {
		delete(notifPushTokens, deviceID)
	}
	notifMu.Unlock()
	if !ok || rec.UserID != u.ID {
		writeErr(w, http.StatusNotFound, "token not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}
