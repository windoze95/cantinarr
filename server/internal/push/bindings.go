package push

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/windoze95/cantinarr-server/internal/secrets"
)

var errStaleBinding = errors.New("push registration changed")

type binding struct {
	ID, Device, Slot, Transport, Credential, GatewayRow string
	User                                                int64
	Managed                                             bool
	RelayAlias                                          string
}

const selectBindings = `SELECT b.id,b.device_id,b.slot,b.transport,b.credential,b.gateway_row,d.user_id,b.maintenance!='',COALESCE(NULLIF(b.relay_alias,''),b.id)
	FROM push_bindings b JOIN devices d ON d.id=b.device_id
	WHERE d.revoked_at IS NULL AND (b.expires=0 OR b.expires>unixepoch())`

func scanBinding(row interface{ Scan(...any) error }) (b binding, err error) {
	err = row.Scan(&b.ID, &b.Device, &b.Slot, &b.Transport, &b.Credential, &b.GatewayRow, &b.User, &b.Managed, &b.RelayAlias)
	return
}

func digest(secret string) string {
	hash := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(hash[:])
}

func openCredential(c *secrets.Cipher, sealed string) (string, error) {
	if c == nil || !secrets.IsEncrypted(sealed) {
		return "", errors.New("could not open push credential")
	}
	return c.Decrypt(sealed)
}

// MigrateLegacyBindings moves only live, owned relay registrations. A new
// opaque caller device ID isolates each token generation from old gateway rows.
// Queuing deletion of the old caller ID is safe even after the upsert: the
// current token will have moved to its new ID. No direct credential ever
// appears in the legacy table, even on a later binary downgrade.
func (m *Manager) MigrateLegacyBindings() error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT t.device_id,t.platform,t.token FROM push_tokens t
		JOIN devices d ON d.id=t.device_id AND d.user_id=t.user_id AND d.revoked_at IS NULL
		WHERE t.platform IN ('ios','android') AND NOT EXISTS
		(SELECT 1 FROM push_device_state s WHERE s.device_id=t.device_id AND s.managed=1)`)
	if err != nil {
		return err
	}
	type legacy struct{ device, platform, token string }
	var pending []legacy
	for rows.Next() {
		var v legacy
		if err := rows.Scan(&v.device, &v.platform, &v.token); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, v)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, v := range pending {
		if _, err := m.replaceRelay(tx, v.device, v.platform, v.token, ""); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO push_relay_cleanup SELECT device_id FROM push_tokens`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM push_tokens`); err != nil {
		return err
	}
	return tx.Commit()
}

// replaceRelay returns the candidate to register, reusing an identical
// candidate/active token on retries. The old active route survives an outage.
func (m *Manager) replaceRelay(tx *sql.Tx, device, platform, token, requestedID string) (string, error) {
	if m.cipher == nil {
		return "", errors.New("push credential storage unavailable")
	}
	for _, slot := range []string{"candidate", "active"} {
		var id, sealed string
		err := tx.QueryRow(`SELECT id,credential FROM push_bindings WHERE device_id=? AND slot=? AND transport=?`, device, slot, platform).Scan(&id, &sealed)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		current, err := openCredential(m.cipher, sealed)
		if err != nil {
			return "", err
		}
		if current == token && (requestedID == "" || requestedID == id) {
			return id, nil
		}
	}
	id := requestedID
	if id == "" {
		var err error
		id, err = newID()
		if err != nil {
			return "", err
		}
	}
	enc, err := m.cipher.Encrypt(token)
	if err != nil {
		return "", err
	}
	if _, err = tx.Exec(`DELETE FROM push_bindings WHERE device_id=? AND slot='candidate'`, device); err != nil {
		return "", err
	}
	// Only the server allocates gateway destinations. A client-proposed
	// binding ID must never select an old caller ID still on the gateway.
	alias, err := newID()
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(`INSERT INTO push_bindings(id,device_id,slot,transport,credential,relay_alias) VALUES(?,?,'candidate',?,?,?)`, id, device, platform, enc, alias)
	return id, err
}

func activate(tx *sql.Tx, id, device string) error {
	var candidate bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM push_bindings b JOIN devices d ON d.id=b.device_id
		WHERE b.id=? AND b.device_id=? AND b.slot='candidate' AND (b.expires=0 OR b.expires>unixepoch()) AND d.revoked_at IS NULL)`, id, device).Scan(&candidate); err != nil {
		return err
	}
	if !candidate {
		return errStaleBinding
	}
	if _, err := tx.Exec(`DELETE FROM push_bindings WHERE device_id=? AND slot='active'`, device); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE push_bindings SET slot='active',expires=CASE WHEN maintenance!='' THEN ? ELSE 0 END,proof_hash='',proof_until=0 WHERE id=?`, time.Now().Add(bindingLifetime).Unix(), id)
	return err
}

func (m *Manager) registerLegacy(user int64, device, platform, token string) (string, error) {
	tx, err := m.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var allowed bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM devices d LEFT JOIN push_device_state s ON d.id=s.device_id
		WHERE d.id=? AND d.user_id=? AND d.revoked_at IS NULL AND COALESCE(s.managed,0)=0)`, device, user).Scan(&allowed)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", errStaleBinding
	}
	if err = checkMasters(tx, user); err != nil {
		return "", err
	}
	id, err := m.replaceRelay(tx, device, platform, token, "")
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (m *Manager) reconcileRelay(ctx context.Context, client *Client, id string) error {
	// The gateway upserts by token (not ID). Do not allow an older HTTP
	// upsert of the same token to complete after a newer one.
	m.relayMu.Lock()
	defer m.relayMu.Unlock()
	b, err := scanBinding(m.db.QueryRowContext(ctx, selectBindings+` AND b.id=? AND b.transport IN ('ios','android')`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = NewPrefsStore(m.db).checkMasters(b.User); err != nil {
		return err
	}
	token, err := openCredential(m.cipher, b.Credential)
	if err != nil {
		return err
	}
	row, err := client.register(ctx, b.User, b.RelayAlias, b.Transport, token)
	if err != nil {
		return err
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE push_bindings SET gateway_row=? WHERE id=? AND credential=? AND relay_alias=?`, row, b.ID, b.Credential, b.RelayAlias)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		// A concurrent revoke/delete raced the HTTP response.
		_, err = tx.Exec(`INSERT OR IGNORE INTO push_relay_cleanup(target) VALUES(?)`, b.RelayAlias)
	} else if b.Slot == "candidate" {
		if err = checkMasters(tx, b.User); err == nil {
			err = activate(tx, id, b.Device)
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (m *Manager) maintainRelay(ctx context.Context, client *Client, all bool) {
	query := `SELECT b.id FROM push_bindings b JOIN devices d ON d.id=b.device_id
		WHERE b.transport IN ('ios','android') AND d.revoked_at IS NULL`
	if !all {
		query += ` AND (b.slot='candidate' OR b.gateway_row='')`
	}
	ids, err := stringRows(ctx, m.db, query+` ORDER BY b.slot`)
	if err != nil {
		m.logger.Error("push: cannot read relay registrations")
		return
	}
	for _, id := range ids {
		if err := m.reconcileRelay(ctx, client, id); IsUnauthorized(err) {
			m.ReportUnauthorized(client)
			return
		}
	}
	ids, err = stringRows(ctx, m.db, `SELECT target FROM push_relay_cleanup`)
	if err != nil {
		return
	}
	for _, id := range ids {
		err := client.DeleteDevice(ctx, id)
		var status *StatusError
		if err == nil || (errors.As(err, &status) && status.Status == 404) {
			_, _ = m.db.ExecContext(ctx, `DELETE FROM push_relay_cleanup WHERE target=?`, id)
		} else if IsUnauthorized(err) {
			m.ReportUnauthorized(client)
			return
		}
	}
}

func stringRows(ctx context.Context, db *sql.DB, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

const bindingLifetime = 30 * 24 * time.Hour

// The scoped native worker can refresh only its already-selected FCM route.
// Each replacement gets its own relay alias; an old reply cannot activate or
// prune its successor, even if the gateway retains the same internal row ID.
func (m *Manager) rotateFirebase(ctx context.Context, b binding, token string, seq int64) error {
	current, err := openCredential(m.cipher, b.Credential)
	if err != nil {
		return err
	}
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = checkMasters(tx, b.User); err != nil {
		return err
	}
	if current == token {
		res, err := tx.Exec(`UPDATE push_bindings SET subscription_seq=?,expires=CASE WHEN slot='active' THEN ? ELSE expires END
			WHERE id=? AND credential=? AND slot=? AND subscription_seq<=? AND expires>unixepoch()`,
			seq, time.Now().Add(bindingLifetime).Unix(), b.ID, b.Credential, b.Slot, seq)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errStaleBinding
		}
	} else {
		alias, err := newID()
		if err != nil {
			return err
		}
		sealed, err := m.cipher.Encrypt(token)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE push_bindings SET credential=?,relay_alias=?,gateway_row='',slot='candidate',subscription_seq=?,expires=?
			WHERE id=? AND credential=? AND slot=? AND expires>unixepoch() AND subscription_seq<?
			AND NOT EXISTS(SELECT 1 FROM push_bindings WHERE device_id=? AND id!=? AND slot='candidate')`,
			sealed, alias, seq, time.Now().Add(15*time.Minute).Unix(), b.ID, b.Credential, b.Slot, seq, b.Device, b.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errStaleBinding
		}
		if _, err = tx.Exec(`INSERT OR IGNORE INTO push_relay_cleanup(target) VALUES(?)`, b.RelayAlias); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if current == token && b.Slot == "active" {
		return nil
	}
	c := m.Ensure(ctx)
	if c == nil {
		return errors.New("relay unavailable")
	}
	if err = m.reconcileRelay(ctx, c, b.ID); err != nil {
		if IsUnauthorized(err) {
			m.ReportUnauthorized(c)
		}
		return err
	}
	var active bool
	err = m.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM push_bindings WHERE id=? AND slot='active' AND subscription_seq=?)`, b.ID, seq).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return errStaleBinding
	}
	return nil
}
