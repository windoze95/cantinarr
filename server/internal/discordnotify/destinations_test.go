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
	store := tables(destination)
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+store.outbox+` WHERE `+store.owner+`=? AND status=?`, destination, state).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func observeForAll(t *testing.T, s *Service, id int64, view Availability) {
	t.Helper()
	active, err := s.watching(s.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range active {
		if err := s.recordAvailability(c, id, view, "", false); err != nil {
			t.Fatal(err)
		}
	}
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
	start := s.now()
	for _, step := range []struct {
		after time.Duration
		units []string
	}{{0, nil}, {0, []string{"S01E01"}}, {70 * time.Second, []string{"S01E01", "S01E02"}}} {
		s.now = func() time.Time { return start.Add(step.after) }
		observeForAll(t, s, id, view(step.units...))
	}
	// The second arrival is past Discord's minute but inside Telegram's two.
	if got := queued(t, s, destinationDiscord, "pending"); got != 2 {
		t.Fatalf("Discord batches: %d", got)
	}
	var due int64
	var payload string
	if err := s.db.QueryRow(`SELECT next_attempt_at,payload FROM channel_notifications WHERE destination=?`, destinationTelegram).Scan(&due, &payload); err != nil {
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
	observeForAll(t, s, id, f.views[id])
	f.views[id] = view
	observeForAll(t, s, id, view)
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
	id, show := seed(t, s, "movie"), seed(t, s, "tv")
	view := Availability{Subject: Subject{RequestID: show, Title: "A show", MediaType: "tv", TmdbID: 551, InstanceID: "sonarr-a"}, Units: []Unit{{Key: "e1", Label: "S01E01"}}}
	now := s.now().Unix()
	legacy, _ := json.Marshal(map[string]any{
		"enabled": true, "webhook_url": testWebhook, "revision": 7,
		"events":             map[string]bool{RequestPending: true, RequestAvailable: true},
		"availability_epoch": 4, "availability_floor": id, "not_before": now + 30,
	})
	encrypted, err := s.cipher.Encrypt(string(legacy))
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, `DROP TABLE channel_notifications`)
	execSQL(t, s, `DROP TABLE channel_availability`)
	// Build the notification tables as a Discord-only server left them.
	execSQL(t, s, `DROP TABLE discord_notifications;
	CREATE TABLE discord_notifications (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		request_id INTEGER REFERENCES request_log(id) ON DELETE CASCADE,
		event_key TEXT NOT NULL UNIQUE,
		revision INTEGER NOT NULL,
		payload TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending',
		detail TEXT NOT NULL DEFAULT 'Waiting to send.',
		attempts INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		next_attempt_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX discord_notifications_due ON discord_notifications(status,next_attempt_at);
	DROP TABLE discord_availability;
	CREATE TABLE discord_availability (
		request_id INTEGER PRIMARY KEY REFERENCES request_log(id) ON DELETE CASCADE,
		epoch INTEGER NOT NULL, seen TEXT NOT NULL DEFAULT '[]', observed_key TEXT NOT NULL DEFAULT ''
	)`)
	execSQL(t, s, `INSERT INTO settings(key,value) VALUES(?,?)`, settingsKey, encrypted)
	execSQL(t, s, `INSERT INTO discord_availability(request_id,epoch,seen,observed_key) VALUES(?,4,?,'old-key')`, show, `[{"key":"e1","label":"S01E01"}]`)
	batch, _ := json.Marshal(requestAlert{Kind: RequestAvailable, Subject: view.Subject, Parts: []availabilityPart{{RequestID: show, Units: view.Units}}})
	execSQL(t, s, `INSERT INTO discord_notifications(request_id,event_key,revision,payload,created_at,updated_at,next_attempt_at,attempts) VALUES
	(?, 'created:1',7,'{"requires_approval":true}',?,?,?,1)`, id, now, now, now+30)
	execSQL(t, s, `INSERT INTO discord_notifications(event_key,revision,payload,created_at,updated_at,next_attempt_at) VALUES('available:4:legacy',7,?,?,?,?)`, string(batch), now, now, now+60)
	execSQL(t, s, `INSERT INTO discord_notifications(event_key,revision,payload,status,created_at,updated_at) VALUES('old',7,'{}','unconfirmed',?,?)`, now, now)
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
	c, err := upgraded.readConfig(upgraded.db)
	if err != nil || c.Revision != 7 || c.AvailabilityEpoch != 4 || c.AvailabilityFloor != id || c.NotBefore != now+30 || c.GroupingMinutes != 1 {
		t.Fatalf("Discord configuration changed during upgrade: %v", err)
	}
	// After the batch window closed, a replayed episode would open a new batch.
	if err = upgraded.recordAvailability(c, show, view, "old-key", false); err != nil || queued(t, upgraded, destinationDiscord, "pending") != 2 {
		t.Fatalf("upgrade replayed availability: %v", err)
	}
	messages := capture(upgraded)
	for range 2 {
		if err = upgraded.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	d := status(t, upgraded, id)
	if len(*messages) != 2 || d.Status != "sent" || d.Attempts != 2 || queued(t, upgraded, destinationDiscord, "unconfirmed") != 1 {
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
	pin(t, s, id)
	s.SetSource(&fakeSource{views: map[int64]Availability{id: view}})
	c, _ := s.readConfig(s.db)
	if err := s.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A second destination does not restart the Discord observation.
	enableTelegram(t, s, map[string]bool{RequestAvailable: true})
	if after, _ := s.readConfig(s.db); after.AvailabilityEpoch != c.AvailabilityEpoch {
		t.Fatal("enabling Telegram reset the shared availability baseline")
	}
	view.Units = []Unit{{Key: "e1", Label: "S01E01"}}
	observeForAll(t, s, id, view)
	if queued(t, s, destinationDiscord, "pending") != 1 || queued(t, s, destinationTelegram, "pending") != 1 {
		t.Fatal("a new episode was not queued for both destinations")
	}
}

func TestLegacyQueueContainsOnlyDiscordAtTheSameRevision(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	enableTelegram(t, s, everyEvent())
	enableWebhook(t, s, "https://receiver.example.test", everyEvent())
	s.RequestCreated(seed(t, s, "movie"), true)
	for _, dest := range destinations {
		c, err := s.readDestination(s.db, dest)
		if err != nil || c.Revision != 1 || queued(t, s, dest, "pending") != 1 {
			t.Fatalf("%s: expected one pending post at revision 1", dest)
		}
	}
	var legacy, channels int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM discord_notifications WHERE status='pending' AND revision=1 AND next_attempt_at<=?`, s.now().Unix()).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM channel_notifications WHERE revision=1 AND next_attempt_at<=?`, s.now().Unix()).Scan(&channels); err != nil {
		t.Fatal(err)
	}
	if legacy != 1 || channels != 2 {
		t.Fatalf("Discord sees %d due rows; channel outbox has %d", legacy, channels)
	}
}

func TestNewWatcherAfterRestartDoesNotReplayUnobservedImports(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	id := seed(t, s, "tv")
	pin(t, s, id)
	view := Availability{Subject: Subject{RequestID: id, MediaType: "tv", InstanceID: "sonarr-a"}}
	source := &fakeSource{views: map[int64]Availability{id: view}}
	s.SetSource(source)
	if err := s.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
	view.Units = []Unit{{Key: "episode:1", Label: "S01E01"}}
	source.views[id] = view
	restarted := NewService(s.db, s.cipher, s.externalURL)
	restarted.SetSource(source)
	restarted.now = s.now
	enableTelegram(t, restarted, map[string]bool{RequestAvailable: true})
	if err := restarted.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
	if queued(t, restarted, destinationDiscord, "pending") != 1 || queued(t, restarted, destinationTelegram, "pending") != 0 {
		t.Fatal("an import during downtime is owed only to the existing watcher")
	}
}

func TestUnreadableDestinationIsIsolatedAndCanBeReset(t *testing.T) {
	for _, broken := range destinations {
		t.Run(broken, func(t *testing.T) {
			s := fixture(t)
			server, _ := receiver(t)
			configure := func(dest string) {
				switch dest {
				case destinationDiscord:
					allEvents(t, s)
				case destinationTelegram:
					enableTelegram(t, s, everyEvent())
				case destinationWebhook:
					enableWebhook(t, s, server.URL, everyEvent())
				}
			}
			configure(broken)
			stale, err := s.readDestination(s.db, broken)
			if err != nil {
				t.Fatal(err)
			}
			old := seed(t, s, "tv")
			pin(t, s, old)
			s.RequestCreated(old, true)
			s.RequestCreated(seed(t, s, "movie"), true)
			target := tables(broken)
			execSQL(t, s, `UPDATE `+target.outbox+` SET revision=0 WHERE status='pending'`)
			invalid := "enc:v1:unreadable"
			if broken == destinationWebhook {
				var err error
				invalid, err = s.cipher.Encrypt(`{"enabled":true,"webhook_url":"https://receiver.example.test","signing_secret":"invalid"}`)
				if err != nil {
					t.Fatal(err)
				}
			}
			execSQL(t, s, `UPDATE settings SET value=? WHERE key=?`, invalid, settingsKeys[broken])
			for _, dest := range destinations {
				if dest != broken {
					configure(dest)
				}
			}
			f := &fakeSource{views: map[int64]Availability{old: {Subject: Subject{RequestID: old, MediaType: "tv", Title: "A show", InstanceID: "sonarr-a"}}}}
			s.SetSource(f)
			scan := func() {
				t.Helper()
				if err := s.scanAvailability(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			scan()
			v := f.views[old]
			v.Units = []Unit{{Key: "episode:1", Label: "S01E01"}}
			f.views[old] = v
			scan()
			if f.freshReads != 2 {
				t.Fatalf("two sweeps made %d provider reads", f.freshReads)
			}
			s.RequestCreated(seed(t, s, "movie"), true)
			// Discord and Telegram share a client, with different success envelopes.
			s.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"1","ok":true,"result":{"message_id":1}}`))}, nil
			})
			start := s.now()
			s.now = func() time.Time { return start.Add(time.Minute) }
			send := func() {
				t.Helper()
				if err := s.deliverOne(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			send()
			send()
			for _, dest := range destinations {
				if dest != broken && queued(t, s, dest, "sent") != 2 {
					t.Fatalf("%s lost an eligible event", dest)
				}
			}
			handler := map[string]http.HandlerFunc{destinationDiscord: s.Handler, destinationTelegram: s.TelegramHandler, destinationWebhook: s.WebhookHandler}[broken]
			call := func(method, path string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				handler(w, httptest.NewRequest(method, path, nil))
				return w
			}
			if w := call("GET", "/"); w.Code != 409 || !strings.Contains(w.Body.String(), `"destination_unreadable"`) {
				t.Fatalf("expected an actionable read error, got %d", w.Code)
			}
			// Leave one interrupted send and new work for the healthy destinations.
			s.RequestCreated(seed(t, s, "book"), true)
			execSQL(t, s, `UPDATE `+target.outbox+` SET status='sending',updated_at=? WHERE request_id=? AND `+target.owner+`=?`, s.now().Unix(), old, broken)
			if w := call("DELETE", "/?reset=true"); w.Code != 204 {
				t.Fatalf("reset: %d", w.Code)
			}
			c, err := s.readDestination(s.db, broken)
			if err != nil || c.Enabled || c.hasTarget() || queued(t, s, broken, "unconfirmed") != 1 || queued(t, s, broken, "cancelled") != 1 {
				t.Fatal("reset did not clear just the saved destination and retire its work")
			}
			for _, dest := range destinations {
				if dest != broken && queued(t, s, dest, "pending") != 1 {
					t.Fatalf("reset cancelled a waiting %s post", dest)
				}
			}
			restarted := NewService(s.db, s.cipher, s.externalURL)
			restarted.client, restarted.now = s.client, s.now
			restarted.SetSource(f)
			s = restarted
			configure(broken)
			// A result from the old activation must not seed the new target.
			if err := s.recordAvailability(stale, old, Availability{Subject: v.Subject}, "stale", false); err != nil {
				t.Fatal(err)
			}
			scan()
			send()
			if queued(t, s, broken, "pending")+queued(t, s, broken, "sent") != 0 {
				t.Fatal("re-enable replayed a retired post or an old episode")
			}
			v.Units = append(v.Units, Unit{Key: "episode:2", Label: "S01E02"})
			f.views[old] = v
			scan()
			for _, dest := range destinations {
				if queued(t, s, dest, "pending") != 1 {
					t.Fatalf("%s lost the next episode", dest)
				}
			}
		})
	}
}

func TestAvailabilityReceiptCommitsWithItsDestinationBatch(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	enableTelegram(t, s, map[string]bool{RequestAvailable: true})
	id := seed(t, s, "tv")
	pin(t, s, id)
	s.SetSource(&fakeSource{views: map[int64]Availability{id: {
		Subject: Subject{RequestID: id, MediaType: "tv", InstanceID: "sonarr-a"},
		Units:   []Unit{{Key: "episode:1", Label: "S01E01"}},
	}}})
	execSQL(t, s, `CREATE TRIGGER offline BEFORE INSERT ON channel_notifications BEGIN SELECT RAISE(ABORT,'test write failure'); END`)
	if err := s.scanAvailability(context.Background()); err == nil {
		t.Fatal("lost the queue write error")
	}
	if queued(t, s, destinationDiscord, "pending") != 1 {
		t.Fatal("healthy batch rolled back")
	}
	execSQL(t, s, `DROP TRIGGER offline`)
	if err := s.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
	if queued(t, s, destinationTelegram, "pending") != 1 || queued(t, s, destinationDiscord, "pending") != 1 {
		t.Fatal("recovering the queue write lost or repeated the availability event")
	}
}
