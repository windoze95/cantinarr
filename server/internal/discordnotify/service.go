package discordnotify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/windoze95/cantinarr-server/internal/secrets"
)

const settingsKey = "discord_notifications"

var errUnreadableDestination = errors.New("saved notification settings are unreadable")

// configuration is one destination's encrypted settings. A Telegram topic is
// ThreadID and its poster switch EmbedPoster; a generic webhook URL is Webhook.
type configuration struct {
	Options
	IncludeAutoApproved bool   `json:"include_auto_approved"`
	Enabled             bool   `json:"enabled"`
	Webhook             string `json:"webhook_url"`
	BotToken            string `json:"bot_token,omitempty"`
	ChatID              string `json:"chat_id,omitempty"`
	Silent              bool   `json:"silent,omitempty"`
	Secret              string `json:"signing_secret,omitempty"`
	UseProxy            bool   `json:"use_proxy,omitempty"`
	Revision            int64  `json:"revision"`
	NotBefore           int64  `json:"not_before"`
	AvailabilityEpoch   int64  `json:"availability_epoch"`
	AvailabilityFloor   int64  `json:"availability_floor"`
	destination         string
}

type Settings struct {
	Options
	IncludeAutoApproved bool       `json:"include_auto_approved"`
	Enabled             bool       `json:"enabled"`
	HasWebhook          bool       `json:"has_webhook"`
	Recent              []Delivery `json:"recent"`
	Error               string     `json:"error,omitempty"`
}

// Service owns the encrypted destination and durable delivery queue. It has
// no dependency on native push or on the request package.
type Service struct {
	db                *sql.DB
	cipher            *secrets.Cipher
	client            *http.Client
	externalURL       func() string
	wake              chan struct{}
	deliveryMu        sync.Mutex // one sender; settings saves wait for an in-flight send
	errorMu           sync.Mutex
	enqueueError      string
	now               func() time.Time
	source            Source
	observeWake       chan struct{}
	observationMu     sync.Mutex
	baselineMu        sync.Mutex
	baseline          scanBaseline
	availabilityError string
}

func NewService(db *sql.DB, cipher *secrets.Cipher, externalURL func() string) *Service {
	return &Service{db: db, cipher: cipher, client: newClient(), externalURL: externalURL, wake: make(chan struct{}, 1), observeWake: make(chan struct{}, 1), now: time.Now}
}

// SetSource is called before Start. All provider and content-policy reads stay
// owned by the request service, rather than a second Discord-specific resolver.
func (s *Service) SetSource(source Source) { s.source = source }

func (s *Service) WakeAvailability() {
	select {
	case s.observeWake <- struct{}{}:
	default:
	}
}

type reader interface{ QueryRow(string, ...any) *sql.Row }

func (s *Service) readConfig(db reader) (configuration, error) {
	return s.readDestination(db, destinationDiscord)
}

func (s *Service) readDestination(db reader, destination string) (configuration, error) {
	c := configuration{destination: destination}
	var stored string
	err := db.QueryRow("SELECT value FROM settings WHERE key=?", settingsKeys[destination]).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		c.defaults()
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if s.cipher == nil {
		return c, errors.New("notification settings encryption is unavailable")
	}
	if !secrets.IsEncrypted(stored) {
		return c, errUnreadableDestination
	}
	plain, err := s.cipher.Decrypt(stored)
	if err != nil || json.Unmarshal([]byte(plain), &c) != nil {
		return c, errUnreadableDestination
	}
	if err = c.normalize(); err != nil {
		return c, errUnreadableDestination
	}
	if c.Enabled && !c.hasTarget() {
		return c, errUnreadableDestination
	}
	c.defaults()
	if destination == destinationDiscord {
		err = c.apply(Update{})
	} else {
		err = c.applyEvents(nil, nil, nil)
	}
	if err != nil {
		return c, errUnreadableDestination
	}
	return c, nil
}

func (s *Service) writeConfig(tx *sql.Tx, c configuration) error {
	if s.cipher == nil {
		return fmt.Errorf("encryption is required to save the %s destination", destinationNames[c.destination])
	}
	plain, _ := json.Marshal(c)
	stored, err := s.cipher.Encrypt(string(plain))
	if err != nil {
		return fmt.Errorf("the %s settings could not be encrypted", destinationNames[c.destination])
	}
	_, err = tx.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", settingsKeys[c.destination], stored)
	return err
}

func (s *Service) Get() (Settings, error) {
	c, err := s.readConfig(s.db)
	if err != nil {
		return Settings{}, err
	}
	out := Settings{Options: c.Options, Enabled: c.Enabled, IncludeAutoApproved: c.IncludeAutoApproved, HasWebhook: c.Webhook != ""}
	out.Recent, out.Error, err = s.deliveries(destinationDiscord)
	return out, err
}

// Save preserves the write-only URL when omitted/blank. Remove is explicit.
func (s *Service) Save(enabled bool, webhook string, remove bool, includeAutoApproved *bool) error {
	return s.SaveUpdate(Update{Enabled: enabled, Webhook: webhook, IncludeAutoApproved: includeAutoApproved}, remove)
}

func (s *Service) SaveUpdate(u Update, remove bool) error {
	return s.save(destinationDiscord, remove, func(c *configuration) error {
		if err := c.apply(u); err != nil {
			return err
		}
		if !remove && u.Webhook != "" {
			c.Webhook = u.Webhook
			if err := c.normalize(); err != nil {
				return err
			}
		}
		c.Enabled = u.Enabled
		return nil
	})
}

// RequestCreated is called only after a genuinely new request was saved.
// Enqueue failure is visible to admins, but cannot undo an accepted request.
func (s *Service) RequestCreated(id int64, approval bool) {
	defer s.WakeAvailability()
	if err := s.enqueue(id, approval); err != nil {
		s.errorMu.Lock()
		s.enqueueError = "A request alert could not be queued. Check the server's database and logs."
		s.errorMu.Unlock()
		slog.Error("Request alert could not be queued", "request_id", id)
	}
}

func (s *Service) enqueue(id int64, approval bool) error {
	a, err := loadRequestAlert(s.db, id)
	if err != nil {
		return err
	}
	a.Kind, a.RequiresApproval = RequestAutoApproved, approval
	if approval {
		a.Kind = RequestPending
	}
	a.ActorID = a.UserID
	return s.queueEvent(fmt.Sprintf("created:%d", id), a)
}

func (s *Service) Start(ctx context.Context) {
	go s.observeAvailability(ctx)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if err := s.deliverOne(ctx); err != nil {
				slog.Error("Notification delivery queue could not be processed")
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-s.wake:
			}
		}
	}()
}

func (s *Service) deliverOne(ctx context.Context) error {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if ctx.Err() != nil {
		return nil
	}
	now := s.now().Unix()
	// A claim lasts longer than the HTTP timeout. A crashed sender may have
	// posted, so its expired claim is unconfirmed, never eligible for replay.
	// One sender takes turns: each destination sends at most one post per pass,
	// so a backlog or cooldown at one never holds up another.
	var failure error
	for _, destination := range destinations {
		if err := s.deliverNext(ctx, destination, now); err != nil {
			failure = err
		}
	}
	return failure
}

func (s *Service) deliverNext(ctx context.Context, destination string, now int64) error {
	t := tables(destination)
	if _, err := s.db.Exec(`UPDATE `+t.outbox+` SET status='unconfirmed',detail='Delivery was interrupted and could not be confirmed; it will not be sent again automatically.',updated_at=?,next_attempt_at=0 WHERE `+t.owner+`=? AND status='sending' AND updated_at<=?`, now, destination, now-30); err != nil {
		return err
	}
	c, err := s.readDestination(s.db, destination)
	if errors.Is(err, errUnreadableDestination) {
		return nil // The settings screen offers a reset.
	}
	if err != nil || !c.Enabled {
		return err
	}
	limit := fmt.Sprintf("The %s delivery retry limit was reached.", destinationNames[destination])
	if _, err = s.db.Exec(`UPDATE `+t.outbox+` SET status='failed',detail=?,updated_at=?,next_attempt_at=0 WHERE status='pending' AND `+t.owner+`=? AND (attempts>=5 OR created_at<=?)`, limit, now, destination, now-86400); err != nil {
		return err
	}
	if now < c.NotBefore {
		return nil
	}
	var id, created, requestID int64
	var attempts int
	var payload string
	// Claim atomically; UPDATE RETURNING prevents two workers sending a row.
	err = s.db.QueryRow(`UPDATE `+t.outbox+` SET status='sending',attempts=attempts+1,updated_at=?,next_attempt_at=0 WHERE id=(SELECT id FROM `+t.outbox+` WHERE status='pending' AND `+t.owner+`=? AND revision=? AND next_attempt_at<=? ORDER BY id LIMIT 1) AND status='pending' RETURNING id,payload,attempts,created_at,COALESCE(request_id,0)`, now, destination, c.Revision, now).Scan(&id, &payload, &attempts, &created, &requestID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var alert requestAlert
	result := sendResult{Status: "failed", Detail: "The saved notification could not be read."}
	preflight := false
	if json.Unmarshal([]byte(payload), &alert) == nil {
		if alert.Subject.RequestID == 0 {
			alert.Subject.RequestID = requestID
		}
		if !c.Events[eventKind(alert)] {
			_, err := s.db.Exec(`UPDATE `+t.outbox+` SET status='cancelled',detail='This event category was turned off.',updated_at=? WHERE id=?`, now, id)
			return err
		}
		external := ""
		if s.externalURL != nil {
			external = s.externalURL()
		}
		payload, prepareErr := s.prepareMessage(ctx, alert, c, external)
		if prepareErr != nil {
			// No HTTP request was made. Unlike an ambiguous Discord response,
			// an unavailable authorization/library read can safely be retried.
			result = sendResult{Status: "pending", Detail: "Waiting to verify current library access and availability.", RetryAfter: 30 * time.Second}
			preflight = true
			attempts--
		} else if payload == nil {
			result = sendResult{Status: "cancelled", Detail: "The notification no longer has an eligible request or recipient."}
		} else if destination != destinationDiscord {
			result = s.post(ctx, c, payload, fmt.Sprintf("msg_%d_%d", created, id), created)
		} else {
			ids := payload["allowed_mentions"].(map[string]any)["users"].([]string)
			if len(ids) > 75 {
				return s.splitMentions(c, id, alert, ids)
			}
			result = send(ctx, s.client, webhookDestination(c), payload)
		}
	}
	next := int64(0)
	if result.Status == "pending" {
		next = retryAt(s.now(), result.RetryAfter)
		if attempts >= 5 || next >= created+86400 {
			result.Status = "failed"
			result.Detail = limit
		}
		// Persist the destination-wide cooldown, including when this event
		// exhausts its own budget. Later requests must respect the same limit.
		if !preflight {
			if err = s.cooldown(c, next); err != nil {
				return err
			}
		}
	}
	if result.Status != "pending" {
		next = 0
	}
	_, err = s.db.Exec(`UPDATE `+t.outbox+` SET status=?,detail=?,updated_at=?,next_attempt_at=?,attempts=? WHERE id=? AND status='sending'`, result.Status, result.Detail, s.now().Unix(), next, attempts, id)
	return err
}

// Discord limits message length as well as explicit mentions. Large audiences
// get separately receipted chunks, each rechecking consent before its send.
func (s *Service) splitMentions(c configuration, id int64, a requestAlert, ids []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for start := 0; start < len(ids); start += 75 {
		a.MentionIDs = ids[start:min(start+75, len(ids))]
		a.SuppressRole = start > 0
		if err = s.insertEvent(tx, c, fmt.Sprintf("mentions:%d:%d", id, start), a, s.now().Unix()); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE discord_notifications SET status='split',detail='The audience was divided into smaller deliveries.',attempts=attempts-1,next_attempt_at=0,updated_at=? WHERE id=? AND status='sending'`, s.now().Unix(), id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// post sends one rendered message to Telegram or a generic webhook. A webhook
// keeps the event time while each attempt renders currently authorized data.
func (s *Service) post(ctx context.Context, c configuration, payload map[string]any, id string, at int64) sendResult {
	if c.destination == destinationTelegram {
		return sendTelegram(ctx, s.client, c, payload)
	}
	payload["timestamp"] = time.Unix(at, 0).UTC().Format(time.RFC3339)
	return sendWebhook(ctx, c, id, payload, s.now())
}

func (s *Service) cooldown(limited configuration, until int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c, err := s.readDestination(tx, limited.destination)
	if err != nil {
		return err
	}
	if c.credential() == limited.credential() {
		c.NotBefore = max(c.NotBefore, until)
		if err = s.writeConfig(tx, c); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) Test(ctx context.Context, webhook string) (Delivery, error) {
	return s.TestUpdate(ctx, Update{Webhook: webhook})
}

func (s *Service) TestUpdate(ctx context.Context, u Update) (Delivery, error) {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	c, err := s.readConfig(s.db)
	if err != nil {
		return Delivery{}, err
	}
	if err = c.apply(u); err != nil {
		return Delivery{}, err
	}
	webhook, savedWebhook := u.Webhook, c.Webhook
	if webhook == "" {
		webhook = c.Webhook
	}
	webhook, err = normalizeWebhook(webhook)
	if err != nil {
		return Delivery{}, err
	}
	if webhook == c.Webhook && s.now().Unix() < c.NotBefore {
		return Delivery{Status: "pending", Detail: "Discord asked us to wait. Try the test again later.", NextAttemptAt: c.NotBefore}, nil
	}
	c.Webhook = webhook
	result := send(ctx, s.client, webhookDestination(c), withAppearance(c, map[string]any{"content": "Cantinarr test notification. Enabled request and report events will appear here.", "allowed_mentions": map[string]any{"parse": []string{}}, "tts": false}))
	d := Delivery{Status: result.Status, Detail: result.Detail, Attempts: 1, UpdatedAt: s.now().Unix()}
	if result.Status == "pending" {
		d.NextAttemptAt = retryAt(s.now(), result.RetryAfter)
		if webhook == savedWebhook {
			err = s.cooldown(c, d.NextAttemptAt)
		}
	}
	return d, err
}

// The queue clock uses whole seconds. Round up so a sub-second send time
// cannot shorten the wait Discord requested.
func retryAt(now time.Time, delay time.Duration) int64 {
	at := now.Add(delay)
	seconds := at.Unix()
	if at.Nanosecond() != 0 {
		seconds++
	}
	return seconds
}
