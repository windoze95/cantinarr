package discordnotify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	projectdb "github.com/windoze95/cantinarr-server/internal/db"
)

const testBotToken = "123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw"
const testChat = "-1001234567890"

func enableTelegram(t *testing.T, s *Service, events map[string]bool) {
	t.Helper()
	chat := testChat
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
}
func enableWebhook(t *testing.T, s *Service, endpoint string, events map[string]bool) {
	t.Helper()
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: endpoint, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
}
func everyEvent() map[string]bool {
	events := map[string]bool{}
	for _, kind := range EventKinds {
		events[kind] = true
	}
	return events
}
func queued(t *testing.T, s *Service, destination, state string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM discord_notifications WHERE destination=? AND status=?`, destination, state).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// telegramOK answers every Bot API call as a delivered message.
func telegramOK(s *Service, calls *int) {
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		*calls++
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":7}}`))}, nil
	})
}

func TestEachDestinationQueuesTheEventsItSelected(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	enableTelegram(t, s, map[string]bool{RequestPending: true})
	enableWebhook(t, s, "https://example.com/hook", map[string]bool{RequestApproved: true})
	id := seed(t, s, "movie")
	execSQL(t, s, `UPDATE request_log SET approved_by=1 WHERE id=?`, id)
	s.RequestCreated(id, true)
	s.NotifyUser(1, "request_decision", map[string]any{"request_id": id, "decision": "approved"})
	for destination, want := range map[string]int{destinationDiscord: 2, destinationTelegram: 1, destinationWebhook: 1} {
		if got := queued(t, s, destination, "pending"); got != want {
			t.Fatalf("%s queued %d, want %d", destination, got, want)
		}
	}
	// Turning a category off cancels that destination's waiting posts only.
	none, chat := map[string]bool{}, testChat
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, ChatID: &chat, Events: &none}, false); err != nil {
		t.Fatal(err)
	}
	if queued(t, s, destinationTelegram, "cancelled") != 1 || queued(t, s, destinationDiscord, "pending") != 2 {
		t.Fatal("a category change crossed destinations")
	}
	// Turning it back on does not replay the cancelled event.
	pending := map[string]bool{RequestPending: true}
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, ChatID: &chat, Events: &pending}, false); err != nil {
		t.Fatal(err)
	}
	if queued(t, s, destinationTelegram, "pending") != 0 {
		t.Fatal("enabling a category replayed history")
	}
	// Replacing a destination cancels its own waiting posts only.
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: "https://example.com/other"}, false); err != nil {
		t.Fatal(err)
	}
	if queued(t, s, destinationWebhook, "cancelled") != 1 || queued(t, s, destinationDiscord, "pending") != 2 {
		t.Fatal("replacing the webhook crossed destinations")
	}
	discord, _ := s.Get()
	telegram, _ := s.GetTelegram()
	webhook, _ := s.GetWebhook()
	if len(discord.Recent) != 2 || len(telegram.Recent) != 1 || len(webhook.Recent) != 1 {
		t.Fatalf("recent deliveries are not per destination: %d %d %d", len(discord.Recent), len(telegram.Recent), len(webhook.Recent))
	}
}

func TestGroupingWindowsArePerDestination(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	if got, err := s.Get(); err != nil || got.GroupingMinutes != 1 {
		t.Fatalf("Discord must keep its 60-second window: %+v %v", got.GroupingMinutes, err)
	}
	two, chat := 2, testChat
	available := map[string]bool{RequestAvailable: true}
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, Events: &available, GroupingMinutes: &two}, false); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int{0, 3, 61, 120} {
		if err := s.SaveTelegram(TelegramUpdate{Enabled: true, ChatID: &chat, GroupingMinutes: &bad}, false); err == nil {
			t.Fatalf("accepted a %d-minute window", bad)
		}
	}
	id := seed(t, s, "tv")
	view := func(keys ...string) Availability {
		v := Availability{Subject: Subject{RequestID: id, Title: "A show", MediaType: "tv", TmdbID: 550, InstanceID: "sonarr-a"}}
		for _, key := range keys {
			v.Units = append(v.Units, Unit{Key: key, Label: key})
		}
		return v
	}
	c, _ := s.readConfig(s.db)
	start := s.now()
	for _, step := range []struct {
		after time.Duration
		units []string
	}{{0, nil}, {0, []string{"S01E01"}}, {70 * time.Second, []string{"S01E01", "S01E02"}}} {
		s.now = func() time.Time { return start.Add(step.after) }
		if err := s.recordAvailability(c, id, view(step.units...), ""); err != nil {
			t.Fatal(err)
		}
	}
	// The second arrival is past Discord's minute but inside Telegram's two.
	if got := queued(t, s, destinationDiscord, "pending"); got != 2 {
		t.Fatalf("Discord batches: %d", got)
	}
	var due int64
	var payload string
	if err := s.db.QueryRow(`SELECT next_attempt_at,payload FROM discord_notifications WHERE destination=?`, destinationTelegram).Scan(&due, &payload); err != nil {
		t.Fatal(err)
	}
	var a requestAlert
	if err := json.Unmarshal([]byte(payload), &a); err != nil || len(a.Parts) != 2 || due != start.Unix()+120 {
		t.Fatalf("Telegram batch: due=%d parts=%d %v", due-start.Unix(), len(a.Parts), err)
	}
}

func TestDeliveryRechecksAccessForEveryDestination(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	enableTelegram(t, s, everyEvent())
	hits := 0
	receiver := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer receiver.Close()
	enableWebhook(t, s, receiver.URL, everyEvent())
	id := seed(t, s, "movie")
	pin(t, s, id)
	execSQL(t, s, `UPDATE request_log SET approved_by=1 WHERE id=?`, id)
	view := Availability{Subject: Subject{RequestID: id, Title: "A title", MediaType: "movie", TmdbID: 550, InstanceID: "sonarr-a"}, Units: []Unit{{Key: "movie", Label: "Ready to watch"}}}
	f := &fakeSource{views: map[int64]Availability{id: {Subject: view.Subject}}}
	s.SetSource(f)
	c, _ := s.readConfig(s.db)
	if err := s.recordAvailability(c, id, f.views[id], ""); err != nil {
		t.Fatal(err)
	}
	f.views[id] = view
	if err := s.recordAvailability(c, id, view, ""); err != nil {
		t.Fatal(err)
	}
	s.NotifyUser(1, "request_decision", map[string]any{"request_id": id, "decision": "approved"})
	// The requester lost access after the events were queued.
	f.blocked = map[int64]bool{1: true}
	calls := 0
	telegramOK(s, &calls)
	start := s.now()
	s.now = func() time.Time { return start.Add(61 * time.Second) }
	for range 3 {
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, destination := range destinations {
		if got := queued(t, s, destination, "cancelled"); got != 2 {
			t.Fatalf("%s cancelled %d of 2 posts", destination, got)
		}
	}
	if calls != 0 || hits != 0 {
		t.Fatalf("posted after access was revoked: telegram=%d webhook=%d", calls, hits)
	}
}

func TestUpgradeKeepsQueuedDiscordPostsAndAvailabilityReceipts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	database, err := projectdb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := fixture(t)
	s.db = database
	execSQL(t, s, `INSERT INTO users(id,username,password_hash) VALUES(1,'requester','')`)
	allEvents(t, s)
	id, show := seed(t, s, "movie"), seed(t, s, "tv")
	s.RequestCreated(id, true)
	view := Availability{Subject: Subject{RequestID: show, Title: "A show", MediaType: "tv", TmdbID: 551, InstanceID: "sonarr-a"}, Units: []Unit{{Key: "e1", Label: "S01E01"}}}
	c, _ := s.readConfig(s.db)
	if err = s.recordAvailability(c, show, view, ""); err != nil {
		t.Fatal(err)
	}
	if before := queued(t, s, destinationDiscord, "pending"); before != 2 {
		t.Fatalf("setup queued %d posts", before)
	}
	// Return the database to a Discord-only release's shape.
	execSQL(t, s, `ALTER TABLE discord_notifications DROP COLUMN destination`)
	execSQL(t, s, `DELETE FROM settings WHERE key=?`, availabilityKey)
	database.Close()
	if database, err = projectdb.Open(path); err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	upgraded := NewService(database, s.cipher, s.externalURL)
	upgraded.now = func() time.Time { return s.now().Add(61 * time.Second) }
	upgraded.SetSource(&fakeSource{views: map[int64]Availability{show: view}})
	if queued(t, upgraded, destinationDiscord, "pending") != 2 {
		t.Fatal("queued Discord rows were not kept")
	}
	if c, err = upgraded.readConfig(upgraded.db); err != nil {
		t.Fatal(err)
	}
	// After the batch window closed, a replayed episode would open a new batch.
	if err = upgraded.recordAvailability(c, show, view, ""); err != nil || queued(t, upgraded, destinationDiscord, "pending") != 2 {
		t.Fatalf("upgrade replayed availability: %v", err)
	}
	messages := capture(upgraded)
	for range 2 {
		if err = upgraded.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(*messages) != 2 || status(t, upgraded, id).Status != "sent" {
		t.Fatalf("queued Discord post did not deliver after the upgrade: %d", len(*messages))
	}
	telegram, _ := upgraded.GetTelegram()
	webhook, _ := upgraded.GetWebhook()
	if telegram.Enabled || webhook.Enabled || queued(t, upgraded, destinationTelegram, "pending")+queued(t, upgraded, destinationWebhook, "pending") != 0 {
		t.Fatal("new destinations started enabled or queued posts")
	}
}

func TestNewlyWatchingDestinationJoinsTheCurrentObservation(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	id := seed(t, s, "tv")
	view := Availability{Subject: Subject{RequestID: id, Title: "A show", MediaType: "tv", TmdbID: 550, InstanceID: "sonarr-a"}}
	c, _ := s.readConfig(s.db)
	if err := s.recordAvailability(c, id, view, ""); err != nil {
		t.Fatal(err)
	}
	// A second destination does not restart the Discord observation.
	enableTelegram(t, s, map[string]bool{RequestAvailable: true})
	if after, _ := s.readConfig(s.db); after.AvailabilityEpoch != c.AvailabilityEpoch {
		t.Fatal("enabling Telegram reset the shared availability baseline")
	}
	view.Units = []Unit{{Key: "e1", Label: "S01E01"}}
	if err := s.recordAvailability(c, id, view, ""); err != nil {
		t.Fatal(err)
	}
	if queued(t, s, destinationDiscord, "pending") != 1 || queued(t, s, destinationTelegram, "pending") != 1 {
		t.Fatal("a new episode was not queued for both destinations")
	}
}
