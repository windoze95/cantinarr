package discordnotify

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// downloadingSource is a library whose Sonarr may still be downloading a
// request's show.
type downloadingSource struct {
	*fakeSource
	downloading map[int64]bool
	checks      int
}

func (d *downloadingSource) DiscordDownloading(_ context.Context, snapshot Availability) (bool, error) {
	d.checks++
	return d.downloading[snapshot.Subject.RequestID], nil
}

// episodes names the given episodes of a season the request covers size
// episodes of.
func episodes(season, size int, numbers ...int) []Unit {
	units := []Unit{}
	for _, n := range numbers {
		units = append(units, Unit{Key: fmt.Sprintf("episode:%d:%d", season, n), Label: fmt.Sprintf("S%02dE%02d", season, n), Season: season, Episode: n, SeasonEpisodes: size})
	}
	return units
}

// deliveredShow is a TV request Sonarr received an hour ago, watched by a
// Telegram chat that posts availability.
func deliveredShow(t *testing.T) (*Service, int64, *downloadingSource) {
	t.Helper()
	s := fixture(t)
	enableTelegram(t, s, map[string]bool{RequestAvailable: true})
	id, source := watchTVRequest(t, s)
	return s, id, source
}

func watchTVRequest(t *testing.T, s *Service) (int64, *downloadingSource) {
	t.Helper()
	id := seed(t, s, "tv")
	pin(t, s, id)
	execSQL(t, s, `UPDATE request_log SET status='requested',completed_at=datetime(?,'unixepoch') WHERE id=?`, s.now().Add(-time.Hour).Unix(), id)
	source := &downloadingSource{fakeSource: &fakeSource{views: map[int64]Availability{id: {
		Subject: Subject{RequestID: id, MediaType: "tv", Title: "A show", InstanceID: "sonarr-a"},
	}}}, downloading: map[int64]bool{}}
	s.SetSource(source)
	return id, source
}

func arrive(t *testing.T, s *Service, source *downloadingSource, id int64, units ...Unit) {
	t.Helper()
	view := source.views[id]
	view.Units = append(view.Units, units...)
	source.views[id] = view
	if err := s.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// post sends what is due once the grouping window has passed and returns its
// Available line, or "" when nothing was waiting.
func post(t *testing.T, s *Service) string {
	t.Helper()
	start := s.now()
	s.now = func() time.Time { return start.Add(61 * time.Second) }
	calls := telegramCapture(s)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) == 0 {
		return ""
	}
	text, _ := (*calls)[0].body["text"].(string)
	_, available, _ := strings.Cut(text, "<b>Available:</b> ")
	available, _, _ = strings.Cut(available, "\n")
	return available
}

func TestTVPostWaitsForSonarrToFinishTheShow(t *testing.T) {
	s, id, source := deliveredShow(t)
	source.downloading[id] = true
	arrive(t, s, source, id, episodes(1, 2, 1, 2)...)
	arrive(t, s, source, id, episodes(2, 3, 1, 3)...)
	if n := queued(t, s, destinationTelegram, "pending"); n != 0 {
		t.Fatalf("%d posts went out while Sonarr was still downloading the show", n)
	}
	// Season 2's second episode is never found; the rest is one post.
	source.downloading[id] = false
	arrive(t, s, source, id)
	if n := queued(t, s, destinationTelegram, "pending"); n != 1 {
		t.Fatalf("finished download queued %d posts", n)
	}
	if got := post(t, s); got != "Season 1; Season 2: episodes 1, 3" {
		t.Fatalf("summary: %q", got)
	}
	// Sonarr is asked only while an episode is waiting to be announced.
	checks := source.checks
	arrive(t, s, source, id)
	if source.checks != checks || queued(t, s, destinationTelegram, "pending") != 0 {
		t.Fatal("an announced show asked Sonarr again or posted again")
	}
}

func TestTVPostStopsWaitingADayAfterDelivery(t *testing.T) {
	s, id, source := deliveredShow(t)
	source.downloading[id] = true
	arrive(t, s, source, id, episodes(1, 2, 1)...)
	if queued(t, s, destinationTelegram, "pending") != 0 {
		t.Fatal("did not wait for Sonarr")
	}
	start := s.now()
	s.now = func() time.Time { return start.Add(downloadHold - time.Hour) }
	arrive(t, s, source, id)
	if queued(t, s, destinationTelegram, "pending") != 1 {
		t.Fatal("a download that never finishes kept the show from being announced")
	}
	if got := post(t, s); got != "Season 1 premiere" {
		t.Fatalf("summary: %q", got)
	}
}

func TestLaterTVEpisodesKeepNormalGrouping(t *testing.T) {
	s, id, source := deliveredShow(t)
	arrive(t, s, source, id, episodes(1, 3, 1, 2)...)
	source.downloading[id] = true
	arrive(t, s, source, id, episodes(1, 3, 3)...)
	if got := post(t, s); got != "Season 1" {
		t.Fatalf("first post: %q", got)
	}
	checks := source.checks
	// Sonarr still has an active download for this title on the same day.
	arrive(t, s, source, id, episodes(2, 10, 2)...)
	if got := post(t, s); got != "Season 2: episode 2" {
		t.Fatalf("later episode: %q", got)
	}
	if source.checks != checks {
		t.Fatal("consulted the queue after the initial batch was recorded")
	}
	now := s.now().Add(7 * 24 * time.Hour)
	s.now = func() time.Time { return now }
	arrive(t, s, source, id, episodes(2, 10, 3)...)
	if got := post(t, s); got != "Season 2: episode 3" {
		t.Fatalf("next week: %q", got)
	}
}

func TestEpisodeSummaries(t *testing.T) {
	// Fifteen seasons of ten episodes, one of which was never found.
	var series []Unit
	for season := 1; season <= 15; season++ {
		numbers := []int{}
		for n := 1; n <= 10; n++ {
			if season != 13 || n != 6 {
				numbers = append(numbers, n)
			}
		}
		series = append(series, episodes(season, 10, numbers...)...)
	}
	for _, tc := range []struct {
		name  string
		units []Unit
		want  string
	}{
		{"whole series with one episode missing", series, "Seasons 1–12; Season 13: episodes 1–5, 7–10; Seasons 14–15"},
		{"premiere", episodes(16, 10, 1), "Season 16 premiere"},
		{"one episode", episodes(2, 10, 5), "Season 2: episode 5"},
		{"scattered episodes", episodes(13, 20, 2, 16), "Season 13: episodes 2, 16"},
		{"whole season after a premiere", append(episodes(2, 2, 1, 2), episodes(3, 8, 1)...), "Season 2; Season 3 premiere"},
		{"season not listed yet", episodes(1, 0, 1, 2), "Season 1: episodes 1–2"},
		{"episodes without numbers", []Unit{{Key: "episode:1", Label: "S01E01"}, {Key: "episode:2", Label: "S01E02"}}, "S01E01, S01E02"},
		{"book formats", []Unit{{Key: "audiobook", Label: "Audiobook ready"}, {Key: "ebook", Label: "eBook ready"}}, "Audiobook ready, eBook ready"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := unitLabels(tc.units); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
