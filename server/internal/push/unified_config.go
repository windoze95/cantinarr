package push

import (
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/windoze95/cantinarr-server/internal/unifiedpush"
)

type directSettings struct {
	unifiedpush.Destination
	Enabled bool `json:"enabled"`
}

type directConfig struct {
	directSettings
	Revision      string `json:"revision"`
	Public        string `json:"public"`
	SealedPrivate string `json:"sealed_private"`
}

func readDirectConfig(db policyReader) (directConfig, error) {
	var out directConfig
	var raw string
	err := db.QueryRow(`SELECT value FROM settings WHERE key='unifiedpush_config'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	err = json.Unmarshal([]byte(raw), &out)
	return out, err
}

func decodePush(w http.ResponseWriter, r *http.Request, body any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if err := dec.Decode(body); err != nil || dec.Decode(new(any)) != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "invalid push request"})
		return false
	}
	return true
}

func (h *Handler) UnifiedPushSettings(w http.ResponseWriter, r *http.Request) {
	if h.mgr == nil || h.mgr.cipher == nil {
		writeJSON(w, 503, map[string]string{"error": "credential storage unavailable"})
		return
	}
	if r.Method == http.MethodPut {
		var settings directSettings
		if !decodePush(w, r, &settings) {
			return
		}
		if (settings.Enabled || settings.Origin != "" || settings.PrivateAddress != "") && settings.Validate() != nil {
			writeJSON(w, 422, map[string]string{"error": "invalid ntfy destination"})
			return
		}
		if err := h.saveDirectConfig(settings); err != nil {
			writeJSON(w, 500, map[string]string{"error": "failed to save ntfy service"})
			return
		}
	}
	c, err := readDirectConfig(h.db)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "failed to read ntfy settings"})
		return
	}
	writeJSON(w, 200, c.directSettings)
}

func (h *Handler) saveDirectConfig(settings directSettings) error {
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	old, err := readDirectConfig(tx)
	if err != nil {
		return err
	}
	if old.directSettings == settings {
		return nil
	}
	old.directSettings = settings
	old.Revision, err = newID()
	if err != nil {
		return err
	}
	if settings.Enabled && old.Public == "" {
		key, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return err
		}
		old.Public = base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes())
		old.SealedPrivate, err = h.mgr.cipher.Encrypt(base64.RawURLEncoding.EncodeToString(key.Bytes()))
		if err != nil {
			return err
		}
	}
	raw, err := json.Marshal(old)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT OR REPLACE INTO settings(key,value) VALUES('unifiedpush_config',?)`, string(raw)); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE push_device_state SET revision=revision+1 WHERE device_id IN
		(SELECT device_id FROM push_bindings WHERE transport='unifiedpush')`); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM push_bindings WHERE transport='unifiedpush'`); err != nil {
		return err
	}
	return tx.Commit()
}

func (m *Manager) DirectEnabled() bool {
	if m == nil || m.db == nil {
		return false
	}
	c, err := readDirectConfig(m.db)
	return err == nil && c.Enabled && c.Validate() == nil
}

func (h *Handler) DirectEnabled() bool {
	return h != nil && h.mgr.DirectEnabled()
}
