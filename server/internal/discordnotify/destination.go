package discordnotify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"time"
)

// Channel destinations share the queue, the availability observer, and the
// delivery-time rechecks. Only settings, rendering, and transport differ.
const (
	destinationDiscord  = "discord"
	destinationTelegram = "telegram"
	destinationWebhook  = "webhook"
)

var destinations = []string{destinationDiscord, destinationTelegram, destinationWebhook}

var settingsKeys = map[string]string{destinationDiscord: settingsKey, destinationTelegram: "telegram_notifications", destinationWebhook: "webhook_notifications"}

var destinationNames = map[string]string{destinationDiscord: "Discord", destinationTelegram: "Telegram", destinationWebhook: "webhook"}

// groupingMinutes are the availability windows an administrator can choose.
var groupingMinutes = map[int]bool{1: true, 2: true, 5: true, 10: true, 15: true, 30: true, 60: true}

// availabilityKey holds the generation of the shared availability receipts.
// Every destination that posts availability reads the same observations.
const availabilityKey = "notification_availability"

type generation struct {
	Epoch int64 `json:"epoch"`
	Floor int64 `json:"floor"`
}

// eventKey keeps Discord's receipts unchanged. Other destinations queue the
// same event under their own name, so each keeps one row per event.
func eventKey(destination, key string) string {
	if destination == destinationDiscord {
		return key
	}
	return destination + ":" + key
}

// target is where a destination posts. Changing it cancels waiting posts.
func (c configuration) target() string {
	if c.destination == destinationTelegram {
		return c.BotToken + "\n" + c.ChatID + "\n" + c.ThreadID
	}
	return c.Webhook + "\n" + c.ThreadID
}

// credential is what a rate limit applies to: a Discord webhook, a Telegram
// bot in one chat, or a webhook URL.
func (c configuration) credential() string {
	if c.destination == destinationTelegram {
		return c.BotToken + "\n" + c.ChatID
	}
	return c.Webhook
}

func (c configuration) hasTarget() bool {
	if c.destination == destinationTelegram {
		return c.BotToken != "" && c.ChatID != ""
	}
	return c.Webhook != ""
}

// removeTarget deletes the write-only credentials; public options remain.
func (c *configuration) removeTarget() {
	c.Webhook, c.BotToken, c.Secret, c.Enabled = "", "", "", false
}

// normalize validates a stored or submitted destination.
func (c *configuration) normalize() (err error) {
	switch c.destination {
	case destinationTelegram:
		return normalizeTelegram(c)
	case destinationWebhook:
		if c.Webhook != "" {
			c.Webhook, err = normalizeEndpoint(c.Webhook)
		}
		if err == nil && c.Secret != "" {
			_, err = signingKey(c.Secret)
		}
		return err
	}
	if c.Webhook != "" {
		c.Webhook, err = normalizeWebhook(c.Webhook)
	}
	return err
}

// readGeneration applies the shared availability generation. Installs upgraded
// from Discord-only releases keep the one Discord's settings recorded until a
// destination starts a new observation.
func (s *Service) readGeneration(db reader, c *configuration) error {
	var stored string
	err := db.QueryRow("SELECT value FROM settings WHERE key=?", availabilityKey).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		if c.destination == destinationDiscord {
			return nil
		}
		d, err := s.readDestination(db, destinationDiscord)
		c.AvailabilityEpoch, c.AvailabilityFloor = d.AvailabilityEpoch, d.AvailabilityFloor
		return err
	}
	var g generation
	if err != nil || json.Unmarshal([]byte(stored), &g) != nil {
		return errors.New("the availability receipts could not be read")
	}
	c.AvailabilityEpoch, c.AvailabilityFloor = g.Epoch, g.Floor
	return nil
}

// watching lists the destinations that post availability.
func (s *Service) watching(db reader) ([]configuration, error) {
	out := []configuration{}
	for _, destination := range destinations {
		c, err := s.readDestination(db, destination)
		if err != nil {
			return nil, err
		}
		if c.Enabled && c.Events[RequestAvailable] {
			out = append(out, c)
		}
	}
	return out, nil
}

// save applies one destination's settings change. Settings saves wait for an
// in-flight send, and a changed target never inherits the old backlog.
func (s *Service) save(destination string, remove bool, change func(*configuration) error) error {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c, err := s.readDestination(tx, destination)
	if err != nil {
		return err
	}
	previous := c
	previous.Events = maps.Clone(c.Events)
	if err = change(&c); err != nil {
		return err
	}
	if remove {
		c.removeTarget()
	}
	name := destinationNames[destination]
	if c.Enabled && !c.hasTarget() {
		return fmt.Errorf("add a %s destination before enabling notifications", name)
	}
	now := s.now().Unix()
	if previous.Enabled != c.Enabled || previous.target() != c.target() {
		c.Revision++
		if previous.credential() != c.credential() {
			c.NotBefore = 0
		}
		if _, err = tx.Exec(`UPDATE discord_notifications SET status='cancelled',detail=?,next_attempt_at=0,updated_at=? WHERE status='pending' AND destination=?`, fmt.Sprintf("Cancelled because the %s configuration changed.", name), now, destination); err != nil {
			return err
		}
	}
	for _, kind := range EventKinds {
		if c.Events[kind] {
			continue
		}
		if _, err = tx.Exec(`UPDATE discord_notifications SET status='cancelled',detail='This event category was turned off.',next_attempt_at=0,updated_at=? WHERE status='pending' AND destination=? AND COALESCE(json_extract(payload,'$.kind'),CASE WHEN json_extract(payload,'$.requires_approval')=1 THEN 'request_pending' ELSE 'request_auto_approved' END)=?`, now, destination, kind); err != nil {
			return err
		}
	}
	if c.Enabled && c.Events[RequestAvailable] && (!previous.Enabled || !previous.Events[RequestAvailable] || previous.target() != c.target()) {
		// Receipts are current while another destination is watching, so a
		// newly watching one joins them. Otherwise the observer was idle and
		// starts a new baseline, never replaying what arrived meanwhile.
		watching, err := s.watching(tx)
		if err != nil {
			return err
		}
		idle := true
		for _, w := range watching {
			idle = idle && w.destination == destination
		}
		if idle {
			c.AvailabilityEpoch++
			if err = tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM request_log`).Scan(&c.AvailabilityFloor); err != nil {
				return err
			}
			data, _ := json.Marshal(generation{Epoch: c.AvailabilityEpoch, Floor: c.AvailabilityFloor})
			if _, err = tx.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", availabilityKey, string(data)); err != nil {
				return err
			}
		}
	}
	if err = s.writeConfig(tx, c); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.WakeAvailability()
	return nil
}

// deliveries lists a destination's recent receipts and any service-wide
// queueing or availability problem.
func (s *Service) deliveries(destination string) ([]Delivery, string, error) {
	recent := []Delivery{}
	rows, err := s.db.Query(`SELECT COALESCE(request_id,0),status,detail,attempts,updated_at,next_attempt_at,payload FROM discord_notifications WHERE destination=? ORDER BY id DESC LIMIT 20`, destination)
	if err != nil {
		return recent, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var d Delivery
		var payload string
		if err := rows.Scan(&d.RequestID, &d.Status, &d.Detail, &d.Attempts, &d.UpdatedAt, &d.NextAttemptAt, &payload); err != nil {
			return recent, "", err
		}
		var a requestAlert
		if json.Unmarshal([]byte(payload), &a) == nil {
			d.Event = eventKind(a)
			d.IssueID = a.IssueID
		}
		recent = append(recent, d)
	}
	s.errorMu.Lock()
	problem := s.enqueueError
	if problem == "" {
		problem = s.availabilityError
	}
	s.errorMu.Unlock()
	return recent, problem, rows.Err()
}

// test sends a sample with entered values without saving them. A saved
// destination's cooldown still applies to its own credential.
func (s *Service) test(ctx context.Context, destination string, change func(*configuration) error, sample map[string]any) (Delivery, error) {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	c, err := s.readDestination(s.db, destination)
	if err != nil {
		return Delivery{}, err
	}
	saved := c.credential()
	if err = change(&c); err != nil {
		return Delivery{}, err
	}
	if !c.hasTarget() {
		return Delivery{}, fmt.Errorf("add a %s destination before testing", destinationNames[destination])
	}
	if c.credential() == saved && s.now().Unix() < c.NotBefore {
		who := "Telegram"
		if destination == destinationWebhook {
			who = "The webhook"
		}
		return Delivery{Status: "pending", Detail: who + " asked us to wait. Try the test again later.", NextAttemptAt: c.NotBefore}, nil
	}
	result := s.post(ctx, c, sample, fmt.Sprintf("msg_test_%d", s.now().UnixNano()), s.now().Unix())
	d := Delivery{Status: result.Status, Detail: result.Detail, Attempts: 1, UpdatedAt: s.now().Unix()}
	if result.Status == "pending" {
		d.NextAttemptAt = retryAt(s.now(), result.RetryAfter)
		if c.credential() == saved {
			err = s.cooldown(c, d.NextAttemptAt)
		}
	}
	return d, err
}

// retryDelay honours the longer of a Retry-After header and a body hint,
// within one day. An absent or invalid hint waits a minute.
func retryDelay(header string, hint float64) time.Duration {
	seconds, _ := strconv.ParseFloat(header, 64)
	seconds = math.Max(seconds, hint)
	if math.IsNaN(seconds) || seconds <= 0 {
		seconds = 60
	}
	if math.IsInf(seconds, 0) || seconds > 86400 {
		seconds = 86400
	}
	return time.Duration(math.Ceil(seconds)) * time.Second
}
