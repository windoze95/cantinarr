package discordnotify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLateDestinationsSkipAlreadyObservedTVEpisode(t *testing.T) {
	ctx := context.Background()
	s := fixture(t)
	start := s.now()
	now := start
	s.now = func() time.Time { return now }
	events := map[string]bool{RequestAvailable: true}
	if err := s.SaveUpdate(Update{Enabled: true, Webhook: testWebhook, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
	endpoint, webhookPosts := receiver(t)
	posts := map[string]int{}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "discord.com":
			posts[destinationDiscord]++
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"123456789012345678"}`))}, nil
		case "api.telegram.org":
			posts[destinationTelegram]++
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":7}}`))}, nil
		default:
			t.Fatalf("unexpected outbound destination: %s", r.URL.Hostname())
			return nil, nil
		}
	})
	id := seed(t, s, "tv")
	pin(t, s, id)
	execSQL(t, s, `UPDATE request_log SET status='requested', requested_at=datetime(?,'unixepoch'), completed_at=datetime(?,'unixepoch') WHERE id=?`, start.Unix(), start.Unix(), id)
	view := Availability{Subject: Subject{RequestID: id, Title: "A show", MediaType: "tv", TmdbID: 550, InstanceID: "sonarr-a"}}
	source := &downloadingSource{fakeSource: &fakeSource{
		views: map[int64]Availability{id: view},
		keys:  map[int64]string{id: "no imports"},
	}, downloading: map[int64]bool{}}
	s.SetSource(source)
	scan := func() {
		t.Helper()
		if err := s.scanAvailability(ctx); err != nil {
			t.Fatal(err)
		}
	}
	scan()

	now = start.Add(30 * time.Second)
	view.Units = episodes(1, 10, 1)
	source.views[id], source.keys[id], source.downloading[id] = view, "E01 imported", true
	scan()
	if got := queued(t, s, destinationDiscord, "pending"); got != 0 {
		t.Errorf("Discord queued %d posts while E02 was downloading; want none", got)
	}

	now = start.Add(35 * time.Second)
	reads := source.freshReads
	scan()
	if source.freshReads != reads {
		t.Fatal("an unchanged observation key within the refresh interval triggered a full read")
	}

	now = start.Add(45 * time.Second)
	chat, telegramWindow, webhookWindow := testChat, 2, 5
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, Events: &events, GroupingMinutes: &telegramWindow}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveWebhook(WebhookUpdate{Enabled: true, URL: endpoint.URL, Events: &events, GroupingMinutes: &webhookWindow}, false); err != nil {
		t.Fatal(err)
	}

	// Import before the next sweep so a fresh read cannot silently baseline E01.
	now = start.Add(time.Minute)
	view.Units = episodes(1, 10, 1, 2)
	source.views[id], source.keys[id], source.downloading[id] = view, "E02 imported", false
	scan()

	batches := []struct {
		destination string
		deadline    time.Duration
		keys        []string
	}{
		{destinationDiscord, 2 * time.Minute, []string{"episode:1:1", "episode:1:2"}},
		{destinationTelegram, 3 * time.Minute, []string{"episode:1:2"}},
		{destinationWebhook, 6 * time.Minute, []string{"episode:1:2"}},
	}
	for _, want := range batches {
		store := tables(want.destination)
		if n := queued(t, s, want.destination, "pending"); n != 1 {
			t.Fatalf("%s: %d pending batches, want one", want.destination, n)
		}
		var payload string
		var deadline int64
		err := s.db.QueryRow(`SELECT payload,next_attempt_at FROM `+store.outbox+` WHERE `+store.owner+`=? AND status='pending'`, want.destination).Scan(&payload, &deadline)
		if err != nil {
			t.Fatal(err)
		}
		var alert requestAlert
		if err := json.Unmarshal([]byte(payload), &alert); err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, part := range alert.Parts {
			for _, unit := range part.Units {
				keys = append(keys, unit.Key)
			}
		}
		t.Logf("%s queued %v, due at +%ds", want.destination, keys, deadline-start.Unix())
		if !slices.Equal(keys, want.keys) || deadline != start.Add(want.deadline).Unix() {
			t.Errorf("%s: want %v due at +%s", want.destination, want.keys, want.deadline)
		}
	}

	deliver := func(at time.Duration, wantDiscord, wantTelegram, wantWebhook int) {
		t.Helper()
		now = start.Add(at)
		if err := s.deliverOne(ctx); err != nil {
			t.Fatal(err)
		}
		if got := [3]int{posts[destinationDiscord], posts[destinationTelegram], len(*webhookPosts)}; got != [3]int{wantDiscord, wantTelegram, wantWebhook} {
			t.Errorf("at +%s: outbound Discord/Telegram/webhook = %v, want [%d %d %d]", at, got, wantDiscord, wantTelegram, wantWebhook)
		}
	}
	deliver(2*time.Minute-time.Second, 0, 0, 0)
	deliver(2*time.Minute, 1, 0, 0)
	deliver(3*time.Minute-time.Second, 1, 0, 0)
	deliver(3*time.Minute, 1, 1, 0)
	deliver(6*time.Minute-time.Second, 1, 1, 0)
	deliver(6*time.Minute, 1, 1, 1)

	now = start.Add(7 * time.Minute)
	reads = source.freshReads
	scan()
	if source.freshReads != reads+1 {
		t.Error("rescan did not reread the library after the refresh interval")
	}
	for _, want := range batches {
		if n := queued(t, s, want.destination, "pending"); n != 0 {
			t.Errorf("%s: rescan queued %d duplicate batches", want.destination, n)
		}
	}
	deliver(13*time.Minute, 1, 1, 1)
	for _, want := range batches {
		if n := queued(t, s, want.destination, "sent"); n != 1 {
			t.Errorf("%s: %d sent batches, want one", want.destination, n)
		}
	}
}

func TestLateDestinationCopiesCumulativeTVReceipt(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	id := seed(t, s, "tv")
	pin(t, s, id)
	view := Availability{Subject: Subject{RequestID: id, MediaType: "tv", Title: "A show", InstanceID: "sonarr-a"}}
	source := &fakeSource{views: map[int64]Availability{}}
	s.SetSource(source)
	// E01 was seen earlier but is absent from the snapshot at activation.
	for _, episode := range []int{1, 2} {
		view.Units = episodes(1, 10, episode)
		source.views[id] = view
		if err := s.scanAvailability(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	enableTelegram(t, s, map[string]bool{RequestAvailable: true})
	view.Units = episodes(1, 10, 1, 2)
	source.views[id] = view
	if err := s.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := queued(t, s, destinationTelegram, "pending"); n != 0 {
		t.Fatalf("returning E01 queued %d Telegram posts after activation", n)
	}
}
