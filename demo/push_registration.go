package main

import (
	"crypto/ecdh"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type notifDirectConfig struct {
	Enabled        bool   `json:"enabled"`
	Origin         string `json:"origin"`
	PrivateAddress string `json:"private_address"`
}

type notifRegistrationState struct {
	Revision  int    `json:"revision"`
	Managed   bool   `json:"managed"`
	Relay     bool   `json:"relay"`
	Direct    bool   `json:"unifiedpush"`
	VAPID     string `json:"vapid,omitempty"`
	Active    string `json:"active,omitempty"`
	ActiveID  string `json:"active_binding,omitempty"`
	Pending   string `json:"pending,omitempty"`
	PendingID string `json:"pending_binding,omitempty"`
}

type notifBinding struct {
	deviceID    string
	userID      int
	maintenance [32]byte
	retirement  [32]byte
	sequence    int
	staged      bool
}

// Guarded by notifMu. Only capability digests and registration metadata
// survive a request. No subscription endpoint, auth secret, or token is saved.
var (
	notifDirect        notifDirectConfig
	notifRegistrations = map[string]notifRegistrationState{}
	notifBindings      = map[string]notifBinding{}
	notifBindingID     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	notifBindingKey    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	notifTopic         = regexp.MustCompile(`^up[A-Za-z0-9]{12}$`)
	notifOriginHost    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`)
	notifDemoPublicKey = base64.RawURLEncoding.EncodeToString(elliptic.Marshal(elliptic.P256(), elliptic.P256().Params().Gx, elliptic.P256().Params().Gy))
)

func notifDirectEnabled() bool {
	notifMu.Lock()
	defer notifMu.Unlock()
	return notifDirect.Enabled
}

func notifDirectSettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	notifMu.Lock()
	defer notifMu.Unlock()
	if r.Method == http.MethodPut {
		var next notifDirectConfig
		if !admsDecode(w, r, &next) {
			writeErr(w, http.StatusBadRequest, "invalid push request")
			return
		}
		if next.Enabled || next.Origin != "" || next.PrivateAddress != "" {
			u, err := url.Parse(next.Origin)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
				next.Origin != "https://"+u.Host || len(next.Origin) > 512 || strings.HasSuffix(u.Host, ":") {
				writeErr(w, http.StatusUnprocessableEntity, "invalid ntfy destination")
				return
			}
			pin, pinErr := netip.ParseAddr(next.PrivateAddress)
			host, hostErr := netip.ParseAddr(u.Hostname())
			if port := u.Port(); port != "" {
				n, err := strconv.ParseUint(port, 10, 16)
				if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
					writeErr(w, http.StatusUnprocessableEntity, "invalid ntfy destination")
					return
				}
			}
			if next.PrivateAddress != "" && (pinErr != nil || !pin.IsPrivate() || pin.Zone() != "" || pin.Is4In6() || hostErr == nil && host != pin) ||
				next.PrivateAddress == "" && hostErr == nil && (!host.IsGlobalUnicast() || host.IsPrivate() || host.Is4In6() || host.Zone() != "") ||
				hostErr != nil && !notifOriginHost.MatchString(u.Hostname()) {
				writeErr(w, http.StatusUnprocessableEntity, "invalid ntfy destination")
				return
			}
		}
		if next != notifDirect {
			for id, binding := range notifBindings {
				notifRemoveBindingLocked(id, binding)
			}
			notifDirect = next
		}
	}
	writeJSON(w, http.StatusOK, notifDirect)
}

func notifMastersLocked(w http.ResponseWriter, userID int) bool {
	admsMu.Lock()
	enabled := admsPushPolicy.Enabled
	admsMu.Unlock()
	switch {
	case !enabled:
		writeJSON(w, http.StatusConflict, map[string]string{"code": "push_disabled_by_server", "error": "push notifications disabled by the server"})
	case !notifPrefsLocked(userID).PushEnabled:
		writeJSON(w, http.StatusConflict, map[string]string{"code": "push_disabled_for_user", "error": "push notifications disabled for this account"})
	default:
		return true
	}
	return false
}

func notifRegistration(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	deviceID, _ := r.Context().Value(ctxDeviceKey{}).(string)
	userID := userFrom(r).ID
	notifMu.Lock()
	defer notifMu.Unlock()
	if deviceID == "" || !notifDeviceOwnedBy(deviceID, userID) {
		writeErr(w, http.StatusForbidden, "current device required")
		return
	}
	state := notifRegistrations[deviceID]
	code := http.StatusOK
	if r.Method != http.MethodGet {
		var body struct {
			Revision    int    `json:"revision"`
			Transport   string `json:"transport"`
			Binding     string `json:"binding"`
			Maintenance string `json:"maintenance"`
			Retirement  string `json:"retirement"`
			Token       string `json:"token"`
		}
		if !admsDecode(w, r, &body) {
			writeErr(w, http.StatusBadRequest, "invalid push request")
			return
		}
		if r.Method == http.MethodDelete {
			body.Transport = "off"
		}
		if body.Transport != "off" {
			if !notifMastersLocked(w, userID) {
				return
			}
			if !notifBindingID.MatchString(body.Binding) || !notifBindingKey.MatchString(body.Maintenance) ||
				!notifBindingKey.MatchString(body.Retirement) || body.Maintenance == body.Retirement {
				writeErr(w, http.StatusBadRequest, "invalid binding")
				return
			}
		}
		switch body.Transport {
		case "off":
		case "android":
			writeErr(w, http.StatusUnprocessableEntity, "FCM unavailable")
			return
		case "unifiedpush":
			if !notifDirect.Enabled {
				writeErr(w, http.StatusUnprocessableEntity, "ntfy service unavailable")
				return
			}
		default:
			writeErr(w, http.StatusBadRequest, "unknown transport")
			return
		}
		maintenance := sha256.Sum256([]byte(body.Maintenance))
		existing, exists := notifBindings[body.Binding]
		retry := exists && existing.deviceID == deviceID && existing.maintenance == maintenance
		switch {
		case retry && body.Transport == "unifiedpush":
		case body.Revision != state.Revision || exists:
			writeErr(w, http.StatusConflict, "push registration changed")
			return
		default:
			state.Revision++
			state.Managed = true
			delete(notifBindings, state.PendingID)
			state.Pending, state.PendingID = "", ""
			if body.Transport == "off" {
				delete(notifBindings, state.ActiveID)
				state.Active, state.ActiveID = "", ""
				delete(notifPushTokens, deviceID)
			} else {
				state.Pending, state.PendingID = body.Transport, body.Binding
				notifBindings[body.Binding] = notifBinding{
					deviceID: deviceID, userID: userID, maintenance: maintenance,
					retirement: sha256.Sum256([]byte(body.Retirement)),
				}
			}
			notifRegistrations[deviceID] = state
		}
		if state.Pending != "" && r.Method == http.MethodPut {
			code = http.StatusAccepted
		}
	}
	state.Direct = notifDirect.Enabled
	if state.Direct {
		state.VAPID = notifDemoPublicKey
	}
	writeJSON(w, code, state)
}

func notifRemoveBindingLocked(id string, binding notifBinding) {
	delete(notifBindings, id)
	state := notifRegistrations[binding.deviceID]
	if id == state.PendingID {
		state.Pending, state.PendingID = "", ""
	}
	if id == state.ActiveID {
		state.Active, state.ActiveID = "", ""
	}
	notifRegistrations[binding.deviceID] = state
}

func notifMaintainBinding(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Binding  string `json:"binding"`
		Endpoint string `json:"endpoint"`
		Public   string `json:"p256dh"`
		Auth     string `json:"auth"`
		Nonce    string `json:"nonce"`
		Sequence int    `json:"sequence"`
		Token    string `json:"token"`
	}
	if !admsDecode(w, r, &body) {
		writeErr(w, http.StatusBadRequest, "invalid push request")
		return
	}
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Push ")
	if !notifBindingKey.MatchString(key) || !notifBindingID.MatchString(body.Binding) {
		writeErr(w, http.StatusForbidden, "registration unavailable")
		return
	}
	notifMu.Lock()
	defer notifMu.Unlock()
	binding, found := notifBindings[body.Binding]
	retire := r.Method == http.MethodDelete
	want := binding.maintenance
	if retire {
		want = binding.retirement
	}
	digest := sha256.Sum256([]byte(key))
	if !found || subtle.ConstantTimeCompare(digest[:], want[:]) != 1 || !notifDeviceOwnedBy(binding.deviceID, binding.userID) {
		if retire {
			w.WriteHeader(http.StatusNoContent)
		} else {
			writeErr(w, http.StatusForbidden, "registration unavailable")
		}
		return
	}
	if retire {
		notifRemoveBindingLocked(body.Binding, binding)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !notifMastersLocked(w, binding.userID) {
		return
	}
	state := notifRegistrations[binding.deviceID]
	if r.Method == http.MethodPost {
		// The fixture nonce stands in for the probe a real distributor receives.
		// Only the binding's maintenance capability may complete this transition.
		if body.Nonce != "demo-confirm" || !binding.staged || state.PendingID != body.Binding {
			writeErr(w, http.StatusConflict, "confirmation expired or changed")
			return
		}
		delete(notifBindings, state.ActiveID)
		state.Active, state.ActiveID = state.Pending, state.PendingID
		state.Pending, state.PendingID = "", ""
		notifRegistrations[binding.deviceID] = state
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if body.Sequence < 1 {
		writeErr(w, http.StatusBadRequest, "subscription revision required")
		return
	}
	if body.Sequence <= binding.sequence {
		writeErr(w, http.StatusConflict, "registration changed")
		return
	}
	prefix, suffix := notifDirect.Origin+"/", "?up=1"
	topic := strings.TrimSuffix(strings.TrimPrefix(body.Endpoint, prefix), suffix)
	public, _ := base64.RawURLEncoding.Strict().DecodeString(body.Public)
	_, publicErr := ecdh.P256().NewPublicKey(public)
	auth, authErr := base64.RawURLEncoding.Strict().DecodeString(body.Auth)
	binding.sequence = body.Sequence
	binding.staged = body.Endpoint == prefix+topic+suffix && notifTopic.MatchString(topic) &&
		publicErr == nil && authErr == nil && len(auth) == 16
	notifBindings[body.Binding] = binding
	if state.ActiveID == body.Binding {
		delete(notifBindings, state.PendingID)
		state.Pending, state.PendingID = state.Active, state.ActiveID
		state.Active, state.ActiveID = "", ""
		notifRegistrations[binding.deviceID] = state
	}
	if !binding.staged {
		writeErr(w, http.StatusUnprocessableEntity, "unsupported encrypted subscription")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "verification_pending"})
}

func notifTestUser(w http.ResponseWriter, userID int) {
	notifMu.Lock()
	defer notifMu.Unlock()
	if !notifMastersLocked(w, userID) {
		return
	}
	if !notifDirect.Enabled {
		writeErr(w, http.StatusServiceUnavailable, "push not configured")
		return
	}
	for deviceID, state := range notifRegistrations {
		if state.Active != "" && notifDeviceOwnedBy(deviceID, userID) {
			writeErr(w, http.StatusServiceUnavailable, "Simulated push registration only. No notification was delivered.")
			return
		}
	}
	writeErr(w, http.StatusNotFound, "no registered push devices")
}
