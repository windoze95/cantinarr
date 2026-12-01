package push

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/unifiedpush"
)

var bindingIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
var bindingKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type registrationStatus struct {
	Revision  int64  `json:"revision"`
	Active    string `json:"active,omitempty"`
	ActiveID  string `json:"active_binding,omitempty"`
	Pending   string `json:"pending,omitempty"`
	PendingID string `json:"pending_binding,omitempty"`
	Managed   bool   `json:"managed"`
	Relay     bool   `json:"relay"`
	Direct    bool   `json:"unifiedpush"`
	VAPID     string `json:"vapid,omitempty"`
}

func (h *Handler) status(claims *auth.Claims) (registrationStatus, error) {
	var status registrationStatus
	err := h.db.QueryRow(`SELECT COALESCE(s.revision,0),COALESCE(s.managed,0),
		COALESCE(a.transport,''),COALESCE(a.id,''),COALESCE(p.transport,''),COALESCE(p.id,'')
		FROM devices d LEFT JOIN push_device_state s ON d.id=s.device_id
		LEFT JOIN push_bindings a ON a.device_id=d.id AND a.slot='active' AND (a.expires=0 OR a.expires>unixepoch())
		LEFT JOIN push_bindings p ON p.device_id=d.id AND p.slot='candidate' AND (p.expires=0 OR p.expires>unixepoch())
		WHERE d.id=? AND d.user_id=? AND d.revoked_at IS NULL`, claims.DeviceID, claims.UserID).
		Scan(&status.Revision, &status.Managed, &status.Active, &status.ActiveID, &status.Pending, &status.PendingID)
	if err != nil {
		return status, err
	}
	c, err := readDirectConfig(h.db)
	status.Relay = h.mgr != nil && h.mgr.gatewayURL != ""
	status.Direct = c.Enabled && c.Validate() == nil
	if status.Direct {
		status.VAPID = c.Public
	}
	return status, err
}

type registrationChoice struct {
	Revision    int64  `json:"revision"`
	Transport   string `json:"transport"`
	Binding     string `json:"binding"`
	Maintenance string `json:"maintenance"`
	Retirement  string `json:"retirement"`
	Token       string `json:"token"`
}

func (h *Handler) Registration(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil || claims.DeviceID == "" || !h.deviceBelongsToUser(claims.DeviceID, claims.UserID) {
		writeJSON(w, 403, map[string]string{"error": "current device required"})
		return
	}
	if h.mgr == nil {
		writeJSON(w, 503, map[string]string{"error": "push unavailable"})
		return
	}
	code := http.StatusOK
	if r.Method != http.MethodGet {
		var req registrationChoice
		if !decodePush(w, r, &req) {
			return
		}
		if r.Method == http.MethodDelete {
			req.Transport = "off"
		}
		if req.Transport != "off" {
			if err := h.prefs.checkMasters(claims.UserID); err != nil {
				writeTestPolicyError(w, err)
				return
			}
			if !bindingIDPattern.MatchString(req.Binding) || !bindingKeyPattern.MatchString(req.Maintenance) || !bindingKeyPattern.MatchString(req.Retirement) || req.Maintenance == req.Retirement {
				writeJSON(w, 400, map[string]string{"error": "invalid binding"})
				return
			}
		}
		switch req.Transport {
		case "off":
		case "android":
			if h.mgr.gatewayURL == "" || req.Token == "" || len(req.Token) > maxPushTokenBytes {
				writeJSON(w, 422, map[string]string{"error": "FCM unavailable"})
				return
			}
		case "unifiedpush":
			if !h.mgr.DirectEnabled() {
				writeJSON(w, 422, map[string]string{"error": "ntfy service unavailable"})
				return
			}
		default:
			writeJSON(w, 400, map[string]string{"error": "unknown transport"})
			return
		}
		if err := h.setChoice(claims, req); err != nil {
			if errors.Is(err, errStaleBinding) {
				writeJSON(w, 409, map[string]string{"error": "push registration changed"})
				return
			}
			writeJSON(w, 500, map[string]string{"error": "could not update registration"})
			return
		}
		if req.Transport == "android" {
			if client := h.mgr.Ensure(r.Context()); client != nil {
				err := h.mgr.reconcileRelay(r.Context(), client, req.Binding)
				h.reportIfUnauthorized(client, err)
			}
		}
	}
	status, err := h.status(claims)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": "device unavailable"})
		return
	}
	if status.Pending != "" && r.Method == http.MethodPut {
		code = 202
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, code, status)
}

func (h *Handler) setChoice(c *auth.Claims, req registrationChoice) error {
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT OR IGNORE INTO push_device_state(device_id) SELECT id FROM devices
		WHERE id=? AND user_id=? AND revoked_at IS NULL`, c.DeviceID, c.UserID); err != nil {
		return err
	}
	var revision int64
	if err = tx.QueryRow(`SELECT revision FROM push_device_state s JOIN devices d ON s.device_id=d.id
		WHERE d.id=? AND d.user_id=? AND d.revoked_at IS NULL`, c.DeviceID, c.UserID).Scan(&revision); err != nil {
		return errStaleBinding
	}
	if revision != req.Revision {
		var same bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM push_bindings WHERE device_id=? AND id=? AND transport=? AND maintenance=?)`,
			c.DeviceID, req.Binding, req.Transport, digest(req.Maintenance)).Scan(&same)
		if err == nil && same {
			return nil
		}
		return errStaleBinding
	}
	if req.Transport != "off" {
		if err = checkMasters(tx, c.UserID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`UPDATE push_device_state SET revision=revision+1,managed=1 WHERE device_id=?`, c.DeviceID); err != nil {
		return err
	}
	if req.Transport == "off" {
		if _, err = tx.Exec(`DELETE FROM push_bindings WHERE device_id=?`, c.DeviceID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if _, err = tx.Exec(`DELETE FROM push_bindings WHERE device_id=? AND slot='candidate'`, c.DeviceID); err != nil {
		return err
	}
	if req.Transport == "android" {
		if _, err = h.mgr.replaceRelay(tx, c.DeviceID, "android", req.Token, req.Binding); err != nil {
			return err
		}
	} else {
		config, err := readDirectConfig(tx)
		if err != nil || !config.Enabled {
			return errStaleBinding
		}
		if _, err = tx.Exec(`INSERT INTO push_bindings(id,device_id,slot,transport,config_revision)
			VALUES(?,?,'candidate','unifiedpush',?)`, req.Binding, c.DeviceID, config.Revision); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE push_bindings SET maintenance=?,retirement=?,expires=? WHERE id=?`,
		digest(req.Maintenance), digest(req.Retirement), time.Now().Add(15*time.Minute).Unix(), req.Binding)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Maintenance credentials are random, device-generated and scoped to one
// binding. They never enter the session authenticator. A deletion-only ticket
// may outlive a local sign-out but cannot update or confirm a subscription.
type maintenanceRequest struct {
	Binding  string `json:"binding"`
	Endpoint string `json:"endpoint,omitempty"`
	Public   string `json:"p256dh,omitempty"`
	Auth     string `json:"auth,omitempty"`
	Nonce    string `json:"nonce,omitempty"`
	Sequence int64  `json:"sequence,omitempty"`
	Token    string `json:"token,omitempty"`
}

func (h *Handler) Maintain(w http.ResponseWriter, r *http.Request) {
	var req maintenanceRequest
	if !decodePush(w, r, &req) {
		return
	}
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Push ")
	if !ok || !bindingKeyPattern.MatchString(key) || !bindingIDPattern.MatchString(req.Binding) || h.mgr == nil {
		writeJSON(w, 403, map[string]string{"error": "registration unavailable"})
		return
	}
	retire := r.Method == http.MethodDelete
	column := "maintenance"
	if retire {
		column = "retirement"
	}
	b, err := scanBinding(h.db.QueryRow(selectBindings+` AND b.id=? AND b.`+column+`=?`, req.Binding, digest(key)))
	if err != nil {
		if retire && errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(204)
			return
		}
		writeJSON(w, 403, map[string]string{"error": "registration unavailable"})
		return
	}
	if retire {
		_, err = h.db.Exec(`DELETE FROM push_bindings WHERE id=? AND retirement=?`, b.ID, digest(key))
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "could not remove binding"})
			return
		}
		w.WriteHeader(204)
		return
	}
	if err = h.prefs.checkMasters(b.User); err != nil {
		writeTestPolicyError(w, err)
		return
	}
	if b.Transport == "android" && r.Method == http.MethodPut {
		if req.Token == "" || len(req.Token) > maxPushTokenBytes || req.Sequence < 1 {
			writeJSON(w, 400, map[string]string{"error": "invalid Firebase registration"})
			return
		}
		if err = h.mgr.rotateFirebase(r.Context(), b, req.Token, req.Sequence); err != nil {
			if errors.Is(err, errStaleBinding) {
				writeJSON(w, 409, map[string]string{"error": "registration changed"})
				return
			}
			writeJSON(w, 503, map[string]string{"error": "relay unavailable"})
			return
		}
		w.WriteHeader(204)
		return
	}
	if b.Transport != "unifiedpush" {
		writeJSON(w, 409, map[string]string{"error": "transport changed"})
		return
	}
	cfg, err := readDirectConfig(h.db)
	if err != nil || !cfg.Enabled {
		writeJSON(w, 409, map[string]string{"error": "service disabled"})
		return
	}
	if r.Method == http.MethodPost {
		h.confirm(w, b, cfg, req.Nonce)
		return
	}
	topic, err := cfg.Topic(req.Endpoint)
	sub := unifiedpush.Subscription{Topic: topic, Public: req.Public, Auth: req.Auth}
	if req.Sequence < 1 {
		writeJSON(w, 400, map[string]string{"error": "subscription revision required"})
		return
	}
	if err != nil || sub.Validate() != nil {
		// An unsupported replacement still invalidates its predecessor.
		h.stageSubscription(r.Context(), b, cfg, "", req.Sequence)
		writeJSON(w, 422, map[string]string{"error": "unsupported encrypted subscription"})
		return
	}
	code := h.probe(r.Context(), b, cfg, sub, req.Sequence)
	if code == 204 {
		w.WriteHeader(code)
		return
	}
	writeJSON(w, code, map[string]string{"state": "verification_pending"})
}

// Commit a changed subscription before taking a probe slot or spending rate
// budget. Neither a busy publisher nor a pending voluntary switch makes the
// old endpoint valid again. A stale callback cannot suspend a newer one.
func (h *Handler) stageSubscription(ctx context.Context, b binding, cfg directConfig, sealed string, seq int64) int {
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return 500
	}
	defer tx.Rollback()
	if b.Slot == "active" {
		result, err := tx.Exec(`DELETE FROM push_bindings WHERE id=? AND slot='active' AND credential=? AND subscription_seq<?
			AND EXISTS(SELECT 1 FROM push_bindings WHERE device_id=? AND slot='candidate')`, b.ID, b.Credential, seq, b.Device)
		if err != nil {
			return 500
		}
		if n, _ := result.RowsAffected(); n == 1 {
			if tx.Commit() != nil {
				return 500
			}
			return 409
		}
	}
	result, err := tx.Exec(`UPDATE push_bindings SET slot='candidate',credential=?,subscription_seq=?,
		proof_hash='',proof_until=0,expires=MIN(expires,unixepoch()+900)
		WHERE id=? AND slot=? AND credential=? AND config_revision=? AND expires>unixepoch() AND subscription_seq<?`,
		sealed, seq, b.ID, b.Slot, b.Credential, cfg.Revision, seq)
	if err != nil {
		return 500
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return 409
	}
	if tx.Commit() != nil {
		return 500
	}
	return 200
}

func (h *Handler) probe(ctx context.Context, b binding, cfg directConfig, sub unifiedpush.Subscription, seq int64) int {
	raw, err := json.Marshal(sub)
	if err != nil {
		return 500
	}
	sameSubscription := false
	if b.Credential != "" {
		credential, err := openCredential(h.mgr.cipher, b.Credential)
		if err != nil {
			return 500
		}
		sameSubscription = credential == string(raw)
		if b.Slot == "active" && sameSubscription {
			res, err := h.db.ExecContext(ctx, `UPDATE push_bindings SET expires=?,subscription_seq=? WHERE id=? AND slot='active' AND credential=? AND config_revision=? AND subscription_seq<=? AND expires>unixepoch()`,
				time.Now().Add(bindingLifetime).Unix(), seq, b.ID, b.Credential, cfg.Revision, seq)
			if err == nil {
				if n, _ := res.RowsAffected(); n == 1 {
					return 204
				}
			}
			return 409
		}
	}
	if !sameSubscription {
		sealed, err := h.mgr.cipher.Encrypt(string(raw))
		if err != nil {
			return 500
		}
		if code := h.stageSubscription(ctx, b, cfg, sealed, seq); code != 200 {
			return code
		}
		b.Credential = sealed
	}
	select {
	case h.mgr.probeSlots <- struct{}{}:
		defer func() { <-h.mgr.probeSlots }()
	default:
		return 429
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return 500
	}
	defer tx.Rollback()
	// Rate applies to the device across cancel/recreate, not just the binding.
	if checkMasters(tx, b.User) != nil {
		return 409
	}
	res, err := tx.Exec(`UPDATE push_device_state SET last_probe=unixepoch(),
		probes=CASE WHEN probe_period<=unixepoch()-900 THEN 1 ELSE probes+1 END,
		probe_period=CASE WHEN probe_period<=unixepoch()-900 THEN unixepoch() ELSE probe_period END
		WHERE device_id=? AND last_probe<=unixepoch()-30 AND (probes<5 OR probe_period<=unixepoch()-900)`, b.Device)
	if err != nil {
		return 500
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 429
	}
	nonce := rand.Text()
	res, err = tx.Exec(`UPDATE push_bindings SET proof_hash=?,proof_until=unixepoch()+300,subscription_seq=?
		WHERE id=? AND config_revision=? AND credential=? AND slot='candidate' AND expires>unixepoch()
		AND subscription_seq<=?`, digest(nonce), seq, b.ID, cfg.Revision, b.Credential, seq)
	if err != nil {
		return 500
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 409
	}
	if err = tx.Commit(); err != nil {
		return 500
	}
	if !h.deviceBelongsToUser(b.Device, b.User) || h.prefs.checkMasters(b.User) != nil {
		return 409
	}
	var live bool
	if err = h.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM push_bindings WHERE id=? AND proof_hash=? AND proof_until>unixepoch())`, b.ID, digest(nonce)).Scan(&live); err != nil || !live {
		return 409
	}
	payload, _ := json.Marshal(map[string]any{"binding": b.ID, "kind": "proof", "nonce": nonce, "sequence": seq, "expires": time.Now().Add(5 * time.Minute).Unix()})
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	status, err := h.mgr.publish(ctx, cfg, sub, payload, 300)
	if err != nil || status < 200 || status >= 300 {
		return 503
	}
	return 202
}

func (h *Handler) confirm(w http.ResponseWriter, b binding, cfg directConfig, nonce string) {
	if len(nonce) > 128 || nonce == "" {
		writeJSON(w, 400, map[string]string{"error": "invalid confirmation"})
		return
	}
	tx, err := h.db.Begin()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "storage unavailable"})
		return
	}
	defer tx.Rollback()
	if err = checkMasters(tx, b.User); err != nil {
		writeTestPolicyError(w, err)
		return
	}
	var hash string
	err = tx.QueryRow(`SELECT proof_hash FROM push_bindings WHERE id=? AND slot='candidate' AND config_revision=?
		AND proof_until>unixepoch()`, b.ID, cfg.Revision).Scan(&hash)
	if err != nil || subtle.ConstantTimeCompare([]byte(hash), []byte(digest(nonce))) != 1 {
		writeJSON(w, 409, map[string]string{"error": "confirmation expired or changed"})
		return
	}
	if err = activate(tx, b.ID, b.Device); err != nil {
		writeJSON(w, 409, map[string]string{"error": "registration changed"})
		return
	}
	if err = tx.Commit(); err != nil {
		writeJSON(w, 500, map[string]string{"error": "confirmation failed"})
		return
	}
	w.WriteHeader(204)
}
