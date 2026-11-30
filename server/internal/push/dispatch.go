package push

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/windoze95/cantinarr-server/internal/unifiedpush"
)

func (m *Manager) publish(ctx context.Context, cfg directConfig, sub unifiedpush.Subscription, payload []byte, ttl int) (int, error) {
	key, err := openCredential(m.cipher, cfg.SealedPrivate)
	if err != nil {
		return 0, err
	}
	return m.sendDirect(cfg.Destination, ctx, sub, cfg.Public, key, payload, ttl)
}

func (m *Manager) dispatch(ctx context.Context, client *Client, users []int64, title, body string, data map[string]any, opts SendOptions, allow func([]int64) []int64) (*SendResponse, error) {
	out := &SendResponse{}
	if len(users) == 0 {
		return out, nil
	}
	args := make([]any, len(users))
	for i, id := range users {
		args[i] = id
	}
	rows, err := m.db.QueryContext(ctx, selectBindings+` AND b.slot='active' AND d.user_id IN (`+
		strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")+`) ORDER BY b.id`, args...)
	if err != nil {
		return nil, err
	}
	var relay, direct []binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if b.Transport == "unifiedpush" {
			direct = append(direct, b)
		} else {
			relay = append(relay, b)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Take one snapshot so a concurrent switch cannot send both ways. A
	// slow provider must not spend the other provider's dispatch deadline.
	var relayResponse, directResponse SendResponse
	var relayErr, directErr error
	var workers sync.WaitGroup
	if len(relay) > 0 {
		workers.Go(func() {
			relayErr = m.dispatchBindings(ctx, client, relay, users, title, body, data, opts, allow, &relayResponse)
		})
	}
	if len(direct) > 0 {
		directErr = m.dispatchBindings(ctx, nil, direct, users, title, body, data, opts, allow, &directResponse)
	}
	workers.Wait()
	out.Sent = relayResponse.Sent + directResponse.Sent
	out.Failed = relayResponse.Failed + directResponse.Failed
	out.Results = append(relayResponse.Results, directResponse.Results...)
	return out, errors.Join(relayErr, directErr)
}

func (m *Manager) dispatchBindings(ctx context.Context, client *Client, bindings []binding, users []int64, title, body string, data map[string]any, opts SendOptions, allow func([]int64) []int64, out *SendResponse) error {
	var joined error
	var legacy []binding
	for _, original := range bindings {
		b, err := scanBinding(m.db.QueryRowContext(ctx, selectBindings+` AND b.id=? AND b.device_id=? AND d.user_id=? AND b.credential=? AND b.slot='active'`, original.ID, original.Device, original.User, original.Credential))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if b.Transport != "unifiedpush" && client != nil && !b.Managed {
			legacy = append(legacy, b)
			continue
		}
		if len(allow([]int64{b.User})) == 0 {
			continue
		}
		var result SendResult
		switch {
		case b.Transport == "unifiedpush":
			result = m.deliverDirect(ctx, b, title, body, data, opts)
		case client == nil:
			result = SendResult{DeviceID: b.Device, Error: "provider_unavailable"}
		default:
			payload := copyValues(data)
			payload["push_binding"] = b.ID
			resp, err := client.SendWithOptions(ctx, []string{b.RelayAlias}, title, body, payload, opts)
			if err != nil {
				if IsUnauthorized(err) {
					m.ReportUnauthorized(client)
				}
				joined = errors.Join(joined, err)
				result = SendResult{DeviceID: b.Device, Error: "provider_unavailable"}
			} else {
				m.mergeRelay(ctx, out, resp, map[string]binding{b.GatewayRow: b})
				continue
			}
		}
		out.Results = append(out.Results, result)
		if result.OK {
			out.Sent++
		} else {
			out.Failed++
		}
	}
	if len(legacy) > 0 {
		// Re-read before the batch send. IDs are generation-specific;
		// an intervening rotation can never retarget this event to a new device.
		allowed := map[int64]bool{}
		for _, user := range allow(users) {
			allowed[user] = true
		}
		var eligible []string
		rows := map[string]binding{}
		for _, original := range legacy {
			b, err := scanBinding(m.db.QueryRowContext(ctx, selectBindings+` AND b.id=? AND b.slot='active'`, original.ID))
			if err == nil && b.Device == original.Device && b.User == original.User && b.Credential == original.Credential && allowed[b.User] {
				eligible = append(eligible, b.RelayAlias)
				rows[b.GatewayRow] = b
			}
		}
		if len(eligible) > 0 {
			resp, err := client.SendWithOptions(ctx, eligible, title, body, data, opts)
			if err != nil {
				if IsUnauthorized(err) {
					m.ReportUnauthorized(client)
				}
				joined = errors.Join(joined, err)
				out.Failed += len(eligible)
			} else {
				m.mergeRelay(ctx, out, resp, rows)
			}
		}
	}
	return joined
}

func (m *Manager) mergeRelay(ctx context.Context, out, resp *SendResponse, sent map[string]binding) {
	out.Sent += resp.Sent
	out.Failed += resp.Failed
	for _, r := range resp.Results {
		b, ok := sent[r.DeviceID]
		if !ok {
			continue
		}
		if r.Pruned {
			_, _ = m.db.ExecContext(ctx, `DELETE FROM push_bindings WHERE id=? AND gateway_row=? AND credential=? AND slot='active'`, b.ID, r.DeviceID, b.Credential)
		}
		r.DeviceID = b.Device
		r.Token = ""
		if !r.OK {
			switch r.Error {
			case "UNREGISTERED", "SENDER_ID_MISMATCH", "INVALID_ARGUMENT", "BadDeviceToken", "Unregistered", "provider_not_enabled":
			default:
				r.Error = "provider_rejected"
			}
		}
		out.Results = append(out.Results, r)
	}
}

func copyValues(data map[string]any) map[string]any {
	values := make(map[string]any, len(data)+2)
	maps.Copy(values, data)
	return values
}

func directPayload(id, title, body string, data map[string]any, opts SendOptions) ([]byte, error) {
	values := copyValues(data)
	values["notification_title"] = title
	values["notification_body"] = body
	envelope := map[string]any{"kind": "notification", "binding": id, "expires": time.Now().Add(time.Hour).Unix(), "collapse": opts.CollapseID, "data": values}
	for {
		raw, err := json.Marshal(envelope)
		if err != nil {
			return nil, err
		}
		if len(raw) <= 3993 {
			return raw, nil
		}
		field := "notification_body"
		text := values[field].(string)
		if len(text) == 0 {
			field = "notification_title"
			text = values[field].(string)
		}
		if len(text) == 0 {
			return nil, errors.New("notification identity exceeds payload limit")
		}
		end := max(0, len(text)-(len(raw)-3993))
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		values[field] = text[:end]
	}
}

func (m *Manager) deliverDirect(ctx context.Context, b binding, title, body string, data map[string]any, opts SendOptions) SendResult {
	result := SendResult{DeviceID: b.Device, Error: "provider_unavailable"}
	c, err := readDirectConfig(m.db)
	if err != nil || !c.Enabled {
		return result
	}
	var current bool
	if err = m.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM push_bindings b JOIN devices d ON b.device_id=d.id
		WHERE b.id=? AND b.slot='active' AND b.config_revision=? AND b.credential=? AND d.revoked_at IS NULL)`, b.ID, c.Revision, b.Credential).Scan(&current); err != nil || !current {
		return result
	}
	credential, err := openCredential(m.cipher, b.Credential)
	if err != nil {
		return result
	}
	var sub unifiedpush.Subscription
	if json.Unmarshal([]byte(credential), &sub) != nil {
		return result
	}
	raw, err := directPayload(b.ID, title, body, data, opts)
	if err != nil {
		result.Error = "payload_too_large"
		return result
	}
	status, err := m.publish(ctx, c, sub, raw, 3600)
	if err != nil {
		return result
	}
	switch {
	case status >= 200 && status < 300:
		result.OK = true
		result.Error = ""
	case status == 404 || status == 410:
		res, err := m.db.ExecContext(ctx, `DELETE FROM push_bindings WHERE id=? AND credential=? AND slot='active'`, b.ID, b.Credential)
		if err == nil {
			n, _ := res.RowsAffected()
			result.Pruned = n == 1
		}
		result.Error = "subscription_expired"
	default:
		result.Error = "provider_status_" + strconv.Itoa(status)
	}
	return result
}
