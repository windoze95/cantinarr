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

type destinationTables struct {
	outbox, receipts, owner string
}

// Only these constants are interpolated into SQL. The legacy tables have no
// destination column: every row belongs to Discord.
func tables(destination string) destinationTables {
	if destination == destinationDiscord {
		return destinationTables{"discord_notifications", "discord_availability", "'discord'"}
	}
	return destinationTables{"channel_notifications", "channel_availability", "destination"}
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

// watching lists the destinations that post availability.
func (s *Service) watching(db reader) ([]configuration, error) {
	out := []configuration{}
	for _, destination := range destinations {
		c, err := s.readDestination(db, destination)
		if errors.Is(err, errUnreadableDestination) {
			continue
		}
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
	t := tables(destination)
	if previous.Enabled != c.Enabled || previous.target() != c.target() {
		c.Revision++
		if previous.credential() != c.credential() {
			c.NotBefore = 0
		}
		if _, err = tx.Exec(`UPDATE `+t.outbox+` SET status='cancelled',detail=?,next_attempt_at=0,updated_at=? WHERE status='pending' AND `+t.owner+`=?`, fmt.Sprintf("Cancelled because the %s configuration changed.", name), now, destination); err != nil {
			return err
		}
	}
	for _, kind := range EventKinds {
		if c.Events[kind] {
			continue
		}
		if _, err = tx.Exec(`UPDATE `+t.outbox+` SET status='cancelled',detail='This event category was turned off.',next_attempt_at=0,updated_at=? WHERE status='pending' AND `+t.owner+`=? AND COALESCE(json_extract(payload,'$.kind'),CASE WHEN json_extract(payload,'$.requires_approval')=1 THEN 'request_pending' ELSE 'request_auto_approved' END)=?`, now, destination, kind); err != nil {
			return err
		}
	}
	if c.Enabled && c.Events[RequestAvailable] && (!previous.Enabled || !previous.Events[RequestAvailable] || previous.target() != c.target()) {
		if err = s.startAvailability(tx, &c); err != nil {
			return err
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

// Full reset is explicit. It also works when the old key is unavailable.
func (s *Service) reset(destination string) error {
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := tables(destination)
	now := s.now().Unix()
	if _, err = tx.Exec(`UPDATE `+t.outbox+` SET status='cancelled',detail='Destination reset.',next_attempt_at=0,updated_at=? WHERE `+t.owner+`=? AND status='pending'`, now, destination); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE `+t.outbox+` SET status='unconfirmed',detail='Delivery was interrupted before reset.',next_attempt_at=0,updated_at=? WHERE `+t.owner+`=? AND status='sending'`, now, destination); err != nil {
		return err
	}
	key := settingsKeys[destination]
	// Keep an epoch even for a legacy destination with no separate counter.
	if _, err = tx.Exec(`INSERT INTO settings(key,value) SELECT ?,MAX(1,COALESCE(MAX(epoch),0)) FROM `+t.receipts+` WHERE `+t.owner+`=?
	ON CONFLICT(key) DO UPDATE SET value=MAX(CAST(value AS INTEGER),CAST(excluded.value AS INTEGER))`, key+"_epoch", destination); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM `+t.receipts+` WHERE `+t.owner+`=?`, destination); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM settings WHERE key=?`, key); err != nil {
		return err
	}
	return tx.Commit()
}

// deliveries lists a destination's recent receipts and any service-wide
// queueing or availability problem.
func (s *Service) deliveries(destination string) ([]Delivery, string, error) {
	recent := []Delivery{}
	t := tables(destination)
	rows, err := s.db.Query(`SELECT COALESCE(request_id,0),status,detail,attempts,updated_at,next_attempt_at,payload FROM `+t.outbox+` WHERE `+t.owner+`=? ORDER BY id DESC LIMIT 20`, destination)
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
