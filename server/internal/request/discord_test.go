package request

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/contentnotify"
	"github.com/windoze95/cantinarr-server/internal/contentpolicy"
	"github.com/windoze95/cantinarr-server/internal/discordnotify"
)

func seedDiscordRequest(t *testing.T, s *Service, userID int64, instanceID, mediaType, foreignID, format string, recordID int) int64 {
	t.Helper()
	result, err := s.db.Exec(`INSERT INTO request_log(user_id,instance_id,tmdb_id,media_type,title,foreign_id,book_format,book_record_id,status) VALUES(?,?,550,?,'Requested title',?,?,?,'requested')`, userID, instanceID, mediaType, foreignID, format, recordID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	return id
}

func TestDiscordMovieAvailabilityRequiresOwningLibraryAndCurrentGrant(t *testing.T) {
	var available, offline atomic.Bool
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			w.WriteHeader(503)
			return
		}
		fmt.Fprintf(w, `[{"id":7,"tmdbId":550,"hasFile":%t}]`, available.Load())
	}))
	defer primary.Close()
	sibling := newFakeRadarrServer(t, &fakeRadarr{libraryJSON: `[{"id":8,"tmdbId":550,"hasFile":true}]`})
	s, uid, store, primaryID, siblingID := newTwoRadarrTestService(t, primary.URL, sibling.URL)
	id := seedDiscordRequest(t, s, uid, primaryID, "movie", "", "", 0)
	view, err := s.DiscordAvailability(context.Background(), id, false)
	if err != nil || len(view.Units) != 0 {
		t.Fatalf("sibling satisfied primary: %+v %v", view, err)
	}
	available.Store(true)
	s.InvalidateAvailabilityDigests(primaryID)
	view, err = s.DiscordAvailability(context.Background(), id, false)
	if err != nil || len(view.Units) != 1 || view.Subject.InstanceID != primaryID {
		t.Fatalf("import: %+v %v", view, err)
	}
	if ok, err := s.DiscordAuthorize(context.Background(), uid, view.Subject); err != nil || !ok {
		t.Fatalf("grant: %v %v", ok, err)
	}
	if err = store.SetUserGrants(uid, map[string][]string{"radarr": {siblingID}}); err != nil {
		t.Fatal(err)
	}
	if grants, x := store.ListUserGrants(uid); x != nil {
		t.Fatal(x)
	} else {
		grants["radarr"] = append(grants["radarr"], siblingID)
		if x = store.SetUserGrants(uid, grants); x != nil {
			t.Fatal(x)
		}
	}
	if err = store.SetUserDefault(uid, "radarr", siblingID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DiscordAuthorize(context.Background(), uid, view.Subject); err != nil || ok {
		t.Fatalf("revoked grant: %v %v", ok, err)
	}
	offline.Store(true)
	s.InvalidateAvailabilityDigests(primaryID)
	if _, err = s.DiscordAvailability(context.Background(), id, false); err == nil {
		t.Fatal("outage was read as absence")
	}
}

func TestDiscordBookFormatsFollowBoundRecordAfterRekey(t *testing.T) {
	var audio atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/book" {
			count := 0
			if audio.Load() {
				count = 1
			}
			fmt.Fprintf(w, `[{"id":7,"foreignBookId":"canonical","mediaType":"ebook","statistics":{"bookFileCount":1}},{"id":8,"foreignBookId":"canonical","mediaType":"audiobook","statistics":{"bookFileCount":%d}}]`, count)
			return
		}
		if r.URL.Path == "/api/v1/queue" {
			fmt.Fprint(w, `{"records":[],"totalRecords":0}`)
			return
		}
		t.Errorf("bound record triggered an unrelated lookup: %s", r.URL.Path)
		w.WriteHeader(503)
	}))
	defer upstream.Close()
	s, uid := newChaptarrBookTestService(t, upstream.URL)
	var instanceID string
	if err := s.db.QueryRow(`SELECT id FROM service_instances`).Scan(&instanceID); err != nil {
		t.Fatal(err)
	}
	id := seedDiscordRequest(t, s, uid, instanceID, "book", "old-lookup", "both", 0)
	if _, err := s.db.Exec(`INSERT INTO request_dispatch(request_id,format,state,book_record_id) VALUES(?,'ebook','complete',7),(?,'audiobook','complete',8)`, id, id); err != nil {
		t.Fatal(err)
	}
	view, err := s.DiscordAvailability(context.Background(), id, false)
	if err != nil || len(view.Units) != 1 || view.Units[0].Format != "ebook" || view.Subject.ForeignID != "canonical" {
		t.Fatalf("ebook: %+v %v", view, err)
	}
	audio.Store(true)
	s.InvalidateBookDigests(instanceID)
	view, err = s.DiscordAvailability(context.Background(), id, false)
	if err != nil || len(view.Units) != 2 {
		t.Fatalf("both: %+v %v", view, err)
	}
	if _, err = s.db.Exec(`UPDATE request_dispatch SET state='approval' WHERE request_id=? AND format='audiobook'`, id); err != nil {
		t.Fatal(err)
	}
	view, err = s.DiscordAvailability(context.Background(), id, false)
	if err != nil || len(view.Units) != 1 {
		t.Fatalf("unapproved format leaked: %+v %v", view, err)
	}
}

func TestDiscordPosterReadsTheRequestedBookRecord(t *testing.T) {
	const cover = "https://assets.hardcover.app/castle.jpg"
	for _, tc := range []struct {
		name     string
		recordID int
		status   int
		images   string
		want     string
	}{
		{"provider copy", 7, 200, `[{"coverType":"cover","url":"/MediaCover/Books/7/cover.jpg","remoteUrl":"` + cover + `"}]`, cover},
		{"not downloaded yet", 7, 200, `[{"coverType":"cover","url":null,"remoteUrl":"` + cover + `"}]`, cover},
		{"first image is private", 7, 200, `[{"url":"/MediaCover/Books/7/cover.jpg"},{"remoteUrl":"` + cover + `"}]`, cover},
		{"only private images", 7, 200, `[{"url":"http://chaptarr:8789/MediaCover/Books/7/cover.jpg","remoteUrl":"/MediaCoverProxy/book/7/cover.jpg"}]`, ""},
		{"no artwork", 7, 200, `[]`, ""},
		{"record removed", 7, 404, "", ""},
		{"library offline", 7, 503, "", ""},
		{"not in the library", 0, 200, `[{"remoteUrl":"` + cover + `"}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				if r.URL.Path != "/api/v1/book/7" {
					t.Errorf("artwork triggered an unrelated lookup: %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"id":7,"foreignBookId":"canonical","mediaType":"ebook","images":%s}`, tc.images)
			}))
			defer upstream.Close()
			s, uid := newChaptarrBookTestService(t, upstream.URL)
			var instanceID string
			if err := s.db.QueryRow(`SELECT id FROM service_instances`).Scan(&instanceID); err != nil {
				t.Fatal(err)
			}
			id := seedDiscordRequest(t, s, uid, instanceID, "book", "old-lookup", "ebook", tc.recordID)
			subject := discordnotify.Subject{RequestID: id, MediaType: "book", ForeignID: "canonical", InstanceID: instanceID}
			if got := s.DiscordPoster(context.Background(), subject, nil, nil, "ebook"); got != tc.want {
				t.Fatalf("poster = %q, want %q", got, tc.want)
			}
			if want := int32(min(tc.recordID, 1)); reads.Load() != want {
				t.Fatalf("library reads = %d, want %d", reads.Load(), want)
			}
		})
	}
}

// Each format of a title is its own record. A format still waiting for
// approval has none, so it must not hide the delivered format's cover.
func TestDiscordPosterUsesADeliveredBookFormat(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/book/8" {
			t.Errorf("unexpected lookup: %s", r.URL.Path)
		}
		fmt.Fprint(w, `{"id":8,"mediaType":"audiobook","images":[{"remoteUrl":"https://assets.hardcover.app/audio.jpg"}]}`)
	}))
	defer upstream.Close()
	s, uid := newChaptarrBookTestService(t, upstream.URL)
	var instanceID string
	if err := s.db.QueryRow(`SELECT id FROM service_instances`).Scan(&instanceID); err != nil {
		t.Fatal(err)
	}
	id := seedDiscordRequest(t, s, uid, instanceID, "book", "canonical", "both", 0)
	if _, err := s.db.Exec(`INSERT INTO request_dispatch(request_id,format,state,book_record_id) VALUES(?,'ebook','approval',0),(?,'audiobook','complete',8)`, id, id); err != nil {
		t.Fatal(err)
	}
	subject := discordnotify.Subject{RequestID: id, MediaType: "book", InstanceID: instanceID}
	if got := s.DiscordPoster(context.Background(), subject, nil, nil, "both"); got != "https://assets.hardcover.app/audio.jpg" {
		t.Fatalf("poster = %q", got)
	}
}

// Each format of a title is its own record with its own cover. A post shows
// a cover from a format it announces, read from that format's record, and
// never borrows one from a format it does not announce.
func TestDiscordPosterShowsAnAnnouncedFormatsCover(t *testing.T) {
	const ebookCover, audioCover = "https://assets.hardcover.app/ebook.jpg", "https://assets.hardcover.app/audio.jpg"
	books := map[string]string{
		"/api/v1/book/7": `{"id":7,"mediaType":"ebook","images":[{"remoteUrl":"` + ebookCover + `"}]}`,
		"/api/v1/book/8": `{"id":8,"mediaType":"audiobook","images":[{"remoteUrl":"` + audioCover + `"}]}`,
		"/api/v1/book/9": `{"id":9,"mediaType":"audiobook","images":[{"remoteUrl":"http://chaptarr:8789/MediaCover/Books/9/cover.jpg"}]}`,
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := books[r.URL.Path]
		if !ok {
			t.Errorf("unexpected lookup: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer upstream.Close()
	s, uid := newChaptarrBookTestService(t, upstream.URL)
	var instanceID string
	if err := s.db.QueryRow(`SELECT id FROM service_instances`).Scan(&instanceID); err != nil {
		t.Fatal(err)
	}
	// request saves a book request; a negative record means that format has
	// no delivery row.
	request := func(format string, legacy, ebook, audiobook int) int64 {
		id := seedDiscordRequest(t, s, uid, instanceID, "book", "canonical", format, legacy)
		for _, d := range []struct {
			format string
			record int
		}{{"ebook", ebook}, {"audiobook", audiobook}} {
			if d.record < 0 {
				continue
			}
			if _, err := s.db.Exec(`INSERT INTO request_dispatch(request_id,format,state,book_record_id) VALUES(?,?,'complete',?)`, id, d.format, d.record); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	both, unusable := request("both", 0, 7, 8), request("both", 0, 7, 9)
	legacy := request("both", 7, -1, -1)
	ebookOnly, audioOnly := request("ebook", 0, 7, -1), request("audiobook", 0, -1, 8)
	ebook := discordnotify.Unit{Key: "ebook", Label: "eBook ready", Format: "ebook"}
	audiobook := discordnotify.Unit{Key: "audiobook", Label: "Audiobook ready", Format: "audiobook"}
	for _, tc := range []struct {
		name     string
		request  int64
		units    []discordnotify.Unit
		requests []int64
		want     string
	}{
		{"audiobook after its ebook", both, []discordnotify.Unit{audiobook}, []int64{both}, audioCover},
		{"ebook", both, []discordnotify.Unit{ebook}, []int64{both}, ebookCover},
		{"both formats", both, []discordnotify.Unit{audiobook, ebook}, []int64{both}, audioCover},
		{"narration", both, []discordnotify.Unit{{Key: "narration:en", Label: "Recording available: English", Format: "audiobook", BookID: 8}}, []int64{both}, audioCover},
		{"announced format has no public cover", unusable, []discordnotify.Unit{audiobook}, []int64{unusable}, ""},
		{"another announced format has one", unusable, []discordnotify.Unit{audiobook, ebook}, []int64{unusable}, ebookCover},
		{"one record for both formats", legacy, []discordnotify.Unit{audiobook}, []int64{legacy}, ""},
		{"legacy cover after format mismatch", legacy, []discordnotify.Unit{audiobook, ebook}, []int64{legacy}, ebookCover},
		{"legacy cover before format mismatch", legacy, []discordnotify.Unit{ebook, audiobook}, []int64{legacy}, ebookCover},
		{"grouped requests", ebookOnly, []discordnotify.Unit{audiobook}, []int64{ebookOnly, audioOnly}, audioCover},
		{"request post uses visible format", both, nil, nil, audioCover},
		{"request post has no cover in visible format", unusable, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := discordnotify.Subject{RequestID: tc.request, MediaType: "book", ForeignID: "canonical", InstanceID: instanceID}
			if got := s.DiscordPoster(context.Background(), subject, tc.units, tc.requests, "audiobook"); got != tc.want {
				t.Fatalf("poster = %q, want %q", got, tc.want)
			}
		})
	}
}

// A cover address is checked before it is picked: one that could disclose a
// private link or a credential is skipped for the next, and with none usable
// the post goes out without artwork.
func TestDiscordPosterSkipsUnusableCoverURLs(t *testing.T) {
	const cover = "https://assets.hardcover.app/castle.jpg"
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"plain http", "http://assets.hardcover.app/castle.jpg"},
		{"credentials", "https://reader:secret@assets.hardcover.app/castle.jpg"},
		{"query token", "https://assets.hardcover.app/castle.jpg?apikey=secret"},
		{"fragment", "https://assets.hardcover.app/castle.jpg#cover"},
		{"cluster name", "https://chaptarr/MediaCover/Books/7/cover.jpg"},
		{"private address", "https://192.168.1.20/MediaCover/Books/7/cover.jpg"},
		{"local name", "https://nas.local/MediaCover/Books/7/cover.jpg"},
		{"relative path", "/MediaCoverProxy/book/7/cover.jpg"},
		{"unverified hostname", "https://library.example.org/art/castle.jpg"},
		{"nondefault port", "https://assets.hardcover.app:8443/castle.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var images string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"id":7,"mediaType":"ebook","images":%s}`, images)
			}))
			defer upstream.Close()
			s, uid := newChaptarrBookTestService(t, upstream.URL)
			var instanceID string
			if err := s.db.QueryRow(`SELECT id FROM service_instances`).Scan(&instanceID); err != nil {
				t.Fatal(err)
			}
			id := seedDiscordRequest(t, s, uid, instanceID, "book", "canonical", "ebook", 7)
			subject := discordnotify.Subject{RequestID: id, MediaType: "book", InstanceID: instanceID}
			images = `[{"remoteUrl":"` + tc.raw + `"},{"remoteUrl":"` + cover + `"}]`
			if got := s.DiscordPoster(context.Background(), subject, nil, nil, "ebook"); got != cover {
				t.Fatalf("poster = %q, want the next image", got)
			}
			images = `[{"remoteUrl":"` + tc.raw + `"}]`
			if got := s.DiscordPoster(context.Background(), subject, nil, nil, "ebook"); got != "" {
				t.Fatalf("poster = %q, want none", got)
			}
		})
	}
	// The library's own host is private, whatever its name.
	if got := publicCoverURL("https://assets.hardcover.app/castle.jpg", "https://Assets.Hardcover.App."); got != "" {
		t.Fatalf("library host: %q", got)
	}
	for _, image := range []string{cover, "https://m.media-amazon.com/images/I/cover.jpg", "https://images-na.ssl-images-amazon.com/images/I/cover.jpg"} {
		if got := publicCoverURL(image, "http://chaptarr:8789"); got != image {
			t.Fatalf("provider cover = %q, want %q", got, image)
		}
	}
}

func TestDiscordPosterDoesNotWaitForAStalledLibrary(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer upstream.Close()
	defer close(release)
	restore := posterLookupBudget
	posterLookupBudget = 20 * time.Millisecond
	t.Cleanup(func() { posterLookupBudget = restore })
	s, uid := newChaptarrBookTestService(t, upstream.URL)
	var instanceID string
	if err := s.db.QueryRow(`SELECT id FROM service_instances`).Scan(&instanceID); err != nil {
		t.Fatal(err)
	}
	id := seedDiscordRequest(t, s, uid, instanceID, "book", "canonical", "ebook", 7)
	start := time.Now()
	if got := s.DiscordPoster(context.Background(), discordnotify.Subject{RequestID: id, MediaType: "book", InstanceID: instanceID}, nil, nil, "ebook"); got != "" {
		t.Fatalf("poster = %q", got)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("artwork held the notification for %s", elapsed)
	}
}

func TestDiscordAlbumRequiresVerifiedCompleteAlbum(t *testing.T) {
	for _, tc := range []struct {
		files, total int
		want         bool
	}{{0, 10, false}, {3, 10, false}, {10, 10, true}, {1, 0, false}} {
		t.Run(fmt.Sprintf("%d-of-%d", tc.files, tc.total), func(t *testing.T) {
			fake := &fakeLidarr{albums: fmt.Sprintf(`[{"id":7,"foreignAlbumId":"rekeyed","statistics":{"trackFileCount":%d,"trackCount":%d}}]`, tc.files, tc.total)}
			upstream := httptest.NewServer(fake.handler(t))
			defer upstream.Close()
			s, uid, instanceID := newLidarrMusicTestService(t, upstream.URL)
			id := seedDiscordRequest(t, s, uid, instanceID, "music", "old-id", "", 7)
			view, err := s.DiscordAvailability(context.Background(), id, false)
			if err != nil || (len(view.Units) > 0) != tc.want {
				t.Fatalf("album: %+v %v", view, err)
			}
		})
	}
}

func TestDiscordTVUsesCorrectedStoryPilotAndCurrentContentPolicy(t *testing.T) {
	s, uid, admin, l := newCorrectionLab(t)
	response, err := s.CreateMediaRequest(uid, tvRequest(286801, SeasonScopePilot))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE request_dispatch SET next_attempt_at=0 WHERE request_id=?`, response.RequestID); err != nil {
		t.Fatal(err)
	}
	s.SweepDispatch(context.Background())
	l.mu.Lock()
	for _, ep := range l.episodes {
		if ep["seasonNumber"] != 3 {
			ep["hasFile"] = true
		}
	}
	l.mu.Unlock()
	view, err := s.DiscordAvailability(context.Background(), response.RequestID, false)
	if err != nil || len(view.Units) != 0 {
		t.Fatalf("another story leaked: %+v %v", view, err)
	}
	l.mu.Lock()
	for _, ep := range l.episodes {
		ep["hasFile"] = true
	}
	// Source S01 maps to Sonarr S03, whose inventory also has an unaired E03.
	l.episodes = append(l.episodes, map[string]any{
		"id": 33, "seasonNumber": 3, "episodeNumber": 3, "hasFile": false, "airDateUtc": "2099-01-01T00:00:00Z",
	})
	l.mu.Unlock()
	s.InvalidateAvailabilityDigests(response.InstanceID)
	view, err = s.DiscordAvailability(context.Background(), response.RequestID, false)
	if err != nil || len(view.Units) != 1 || view.Units[0].Label != "S01E01" {
		t.Fatalf("pilot: %+v %v", view, err)
	}
	if unit := view.Units[0]; unit.Season != 1 || unit.Episode != 1 || unit.SeasonEpisodes != 3 {
		t.Errorf("mapped S01 pilot = %+v; want source season 1 with the full mapped season size 3", unit)
	}
	policies := contentpolicy.New(s.db, func() contentpolicy.RawGetter { return &ratingsTMDB{} }, nil)
	s.SetContentPolicy(policies)
	if err = policies.Store.Set(uid, contentpolicy.Policy{MaxMovieRating: "PG", MaxTVRating: "TV-PG", RatingRegion: "US", BlockUnrated: true}); err != nil {
		t.Fatal(err)
	}
	if allowed, err := s.DiscordAuthorize(context.Background(), uid, view.Subject); err != nil || allowed {
		t.Fatalf("kids gate: %v %v", allowed, err)
	}
	match, err := s.TVMatchDetail(admin, 286801, response.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveTVMatch(admin, 286801, TVMatchEdit{Revision: match.Match.Revision, Mode: "paused", InstanceID: response.InstanceID}); err != nil {
		t.Fatal(err)
	}
	// A pause is an administrator's decision, not a library outage.
	if _, err = s.DiscordAvailability(context.Background(), response.RequestID, false); !errors.Is(err, discordnotify.ErrDeferred) {
		t.Fatalf("paused mapping: %v", err)
	}
	if _, err = s.DiscordObservationKey(context.Background(), response.RequestID); !errors.Is(err, discordnotify.ErrDeferred) {
		t.Fatalf("paused observation key: %v", err)
	}
	match, err = s.TVMatchDetail(admin, 286801, response.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveTVMatch(admin, 286801, TVMatchEdit{Revision: match.Match.Revision, Mode: "default", InstanceID: response.InstanceID}); err != nil {
		t.Fatal(err)
	}
	if view, err = s.DiscordAvailability(context.Background(), response.RequestID, true); err != nil || len(view.Units) != 1 {
		t.Fatalf("resumed mapping: %+v %v", view, err)
	}
}

func TestDiscordTVAnnouncesOnlySelectedSeasonOfMultiSeasonShow(t *testing.T) {
	s, uid, _, l := newCorrectionLab(t)
	l.extraSource = true
	l.lookupTVDB = 999999
	req := tvRequest(12345, "")
	req.Seasons = []int{2}
	response, err := s.CreateMediaRequest(uid, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE request_dispatch SET next_attempt_at=0 WHERE request_id=?`, response.RequestID); err != nil {
		t.Fatal(err)
	}
	s.SweepDispatch(context.Background())
	l.mu.Lock()
	l.parent["tmdbId"] = req.TmdbID
	for _, ep := range l.episodes {
		ep["hasFile"] = true
	}
	l.mu.Unlock()
	s.InvalidateAvailabilityDigests(response.InstanceID)
	view, err := s.DiscordAvailability(context.Background(), response.RequestID, false)
	if err != nil || len(view.Units) != 2 {
		t.Fatalf("selected season: %+v %v", view, err)
	}
	for i, label := range []string{"S02E01", "S02E02"} {
		if view.Units[i].Label != label {
			t.Fatalf("unrequested episode: %+v", view.Units)
		}
	}
}

// deliveredSeasonOne requests season 1 of an uncorrected show while TMDB lists
// only that season, then imports both of its episodes.
func deliveredSeasonOne(t *testing.T) (*Service, int64, *CreateResponse, *correctionLab) {
	t.Helper()
	s, uid, _, l := newCorrectionLab(t)
	l.lookupTVDB = 999999
	req := tvRequest(12345, "")
	req.Seasons = []int{1}
	response, err := s.CreateMediaRequest(uid, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE request_dispatch SET next_attempt_at=0 WHERE request_id=?`, response.RequestID); err != nil {
		t.Fatal(err)
	}
	s.SweepDispatch(context.Background())
	l.mu.Lock()
	for _, ep := range l.episodes {
		if ep["seasonNumber"] == 1 {
			ep["hasFile"] = true
		}
	}
	l.mu.Unlock()
	s.InvalidateAvailabilityDigests(response.InstanceID)
	return s, uid, response, l
}

func TestDiscordTVSurvivesANewlyListedSeason(t *testing.T) {
	s, _, response, l := deliveredSeasonOne(t)
	l.mu.Lock()
	l.extraSource = true // TMDB announces season 2 after the request
	l.mu.Unlock()
	view, err := s.DiscordAvailability(context.Background(), response.RequestID, false)
	if err != nil || len(view.Units) != 2 || view.Units[0].Label != "S01E01" {
		t.Fatalf("new season stopped availability: %+v %v", view, err)
	}
	// A different series identity is still a stale match.
	if _, err = s.db.Exec(`UPDATE tmdb_tvdb_cache SET tvdb_id=888888 WHERE tmdb_id=12345`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DiscordAvailability(context.Background(), response.RequestID, false); !errors.Is(err, ErrTVMatchStale) {
		t.Fatalf("changed series: %v", err)
	}
}

func TestDiscordTVEpisodesNameTheirSeason(t *testing.T) {
	s, _, response, l := deliveredSeasonOne(t)
	l.mu.Lock()
	for _, ep := range l.episodes {
		if ep["id"] == 12 {
			ep["hasFile"] = false
		}
	}
	l.mu.Unlock()
	view, err := s.DiscordAvailability(context.Background(), response.RequestID, true)
	if err != nil || len(view.Units) != 1 {
		t.Fatalf("season one: %+v %v", view, err)
	}
	// The missing episode still counts, so the post is not a whole season.
	if unit := view.Units[0]; unit.Season != 1 || unit.Episode != 1 || unit.SeasonEpisodes != 2 {
		t.Fatalf("episode identity: %+v", unit)
	}
}

func TestDiscordDownloadingFollowsTheShowsSonarrQueue(t *testing.T) {
	s, _, response, l := deliveredSeasonOne(t)
	l.mu.Lock()
	for _, ep := range l.episodes {
		if ep["id"] == 12 {
			ep["hasFile"] = false
		}
	}
	l.mu.Unlock()
	view, err := s.DiscordAvailability(context.Background(), response.RequestID, true)
	if err != nil || len(view.Units) != 1 {
		t.Fatalf("partial season: %+v %v", view, err)
	}
	item := func(id, series, episode int, state string, messages ...string) map[string]any {
		status := "ok"
		lines := []map[string]any{}
		if len(messages) > 0 {
			status = "warning"
			lines = append(lines, map[string]any{"title": "Release", "messages": messages})
		}
		return map[string]any{"id": id, "seriesId": series, "episodeId": episode, "status": "downloading", "trackedDownloadStatus": status, "trackedDownloadState": state, "statusMessages": lines, "size": 100, "sizeleft": 50}
	}
	for _, tc := range []struct {
		name  string
		queue []map[string]any
		want  bool
	}{
		{"empty queue", nil, false},
		{"another show", []map[string]any{item(1, 7, 12, "downloading")}, false},
		{"unrequested season", []map[string]any{item(6, 42, 21, "downloading")}, false},
		{"already available episode", []map[string]any{item(7, 42, 11, "downloading")}, false},
		{"unknown episode", []map[string]any{item(8, 42, 0, "downloading")}, false},
		{"downloading", []map[string]any{item(1, 7, 12, "downloading"), item(2, 42, 12, "downloading")}, true},
		{"waiting for its import pass", []map[string]any{item(3, 42, 12, "importPending")}, true},
		{"stalled", []map[string]any{item(4, 42, 12, "downloading", "The download is stalled with no connections")}, false},
		{"failed", []map[string]any{item(5, 42, 12, "failed")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l.mu.Lock()
			l.queue = tc.queue
			l.mu.Unlock()
			if got, err := s.DiscordDownloading(context.Background(), view); err != nil || got != tc.want {
				t.Fatalf("got %v %v, want %v", got, err, tc.want)
			}
		})
	}
	l.mu.Lock()
	l.queueDown = true
	l.mu.Unlock()
	if _, err := s.DiscordDownloading(context.Background(), view); err == nil {
		t.Fatal("an unreadable queue read as finished")
	}
	movieView := contentnotify.Availability{Subject: contentnotify.Subject{MediaType: "movie", InstanceID: response.InstanceID}}
	if got, err := s.DiscordDownloading(context.Background(), movieView); err != nil || got {
		t.Fatalf("a movie request was held: %v %v", got, err)
	}
}

func TestDiscordTVOwnershipWithoutSonarrTMDBIDs(t *testing.T) {
	s, _, response, l := deliveredSeasonOne(t)
	// Sonarr v3 and v4 before 4.0.6 report no series TMDB id.
	l.mu.Lock()
	l.parent["tmdbId"] = 0
	l.mu.Unlock()
	s.InvalidateAvailabilityDigests(response.InstanceID)
	if view, err := s.DiscordAvailability(context.Background(), response.RequestID, false); err != nil || len(view.Units) != 2 {
		t.Fatalf("missing Sonarr TMDB id: %+v %v", view, err)
	}
	// A different id is a split show that needs a TV match.
	l.mu.Lock()
	l.parent["tmdbId"] = 424242
	l.mu.Unlock()
	s.InvalidateAvailabilityDigests(response.InstanceID)
	if _, err := s.DiscordAvailability(context.Background(), response.RequestID, false); !errors.Is(err, ErrTVMatchStale) {
		t.Fatalf("other title: %v", err)
	}
}

func TestDiscordLegacyTVSelectionsAreUnverifiable(t *testing.T) {
	s, uid, response, _ := deliveredSeasonOne(t)
	for _, scope := range []string{SeasonScopeAll, "[0,1]"} {
		id := seedDiscordRequest(t, s, uid, response.InstanceID, "tv", "", "", 0)
		if _, err := s.db.Exec(`UPDATE request_log SET tmdb_id=12345,season_scope=? WHERE id=?`, scope, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DiscordAvailability(context.Background(), id, false); !errors.Is(err, discordnotify.ErrUnverifiable) {
			t.Fatalf("%s: %v", scope, err)
		}
	}
	// An explicit legacy selection of real seasons can still be proved.
	id := seedDiscordRequest(t, s, uid, response.InstanceID, "tv", "", "", 0)
	if _, err := s.db.Exec(`UPDATE request_log SET tmdb_id=12345,season_scope='[1]' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if view, err := s.DiscordAvailability(context.Background(), id, false); err != nil || len(view.Units) != 2 {
		t.Fatalf("legacy explicit: %+v %v", view, err)
	}
}

func TestDiscordTVRepairBaselinesAtDelivery(t *testing.T) {
	s, uid, response, _ := deliveredSeasonOne(t)
	original := seedDiscordRequest(t, s, uid, response.InstanceID, "tv", "", "", 0)
	if _, err := s.db.Exec(`UPDATE request_tv_targets SET repair_of=? WHERE request_id=?`, original, response.RequestID); err != nil {
		t.Fatal(err)
	}
	view, err := s.DiscordAvailability(context.Background(), response.RequestID, false)
	if err != nil || !view.Baseline || len(view.Units) != 2 {
		t.Fatalf("delivered repair: %+v %v", view, err)
	}
	// Before delivery an empty read must not become the repair's baseline.
	if _, err = s.db.Exec(`UPDATE request_dispatch SET state='approval' WHERE request_id=?`, response.RequestID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DiscordAvailability(context.Background(), response.RequestID, false); !errors.Is(err, discordnotify.ErrDeferred) {
		t.Fatalf("undelivered repair: %v", err)
	}
}

func TestDiscordObservationKeyFollowsSelectedSeasonFiles(t *testing.T) {
	s, uid, response, l := deliveredSeasonOne(t)
	ctx := context.Background()
	stats := func(files int, size int64) {
		t.Helper()
		l.mu.Lock()
		for _, v := range l.parent["seasons"].([]any) {
			season := v.(map[string]any)
			season["statistics"] = map[string]any{"episodeFileCount": files, "totalEpisodeCount": 2, "sizeOnDisk": size}
		}
		l.mu.Unlock()
		s.InvalidateAvailabilityDigests(response.InstanceID)
	}
	key := func() string {
		t.Helper()
		k, err := s.DiscordObservationKey(ctx, response.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	stats(2, 100)
	first := key()
	if first == "" || key() != first {
		t.Fatalf("unstable key %q", first)
	}
	stats(2, 150) // a replaced file keeps the count but not the size
	second := key()
	if second == first {
		t.Fatal("a changed file set kept its key")
	}
	stats(1, 150)
	if key() == second {
		t.Fatal("a deleted file kept its key")
	}
	// Missing season statistics are not a stable reading.
	l.mu.Lock()
	for _, v := range l.parent["seasons"].([]any) {
		delete(v.(map[string]any), "statistics")
	}
	l.mu.Unlock()
	s.InvalidateAvailabilityDigests(response.InstanceID)
	if k := key(); k != "" {
		t.Fatalf("missing statistics produced key %q", k)
	}
	movie := seedDiscordRequest(t, s, uid, response.InstanceID, "movie", "", "", 0)
	if k, err := s.DiscordObservationKey(ctx, movie); err != nil || k != "" {
		t.Fatalf("movie key %q %v", k, err)
	}
}

func TestDiscordFreshAvailabilityBypassesEpisodeCache(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after int
		sameKey       bool
	}{
		{"missed import webhook", 0, 1, false},
		{"file reassigned to another episode", 1, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, response, l := deliveredSeasonOne(t)
			ctx := context.Background()
			setEpisode := func(number int) {
				l.mu.Lock()
				defer l.mu.Unlock()
				files, size := 0, 0
				if number > 0 {
					files, size = 1, 100
				}
				for _, v := range l.parent["seasons"].([]any) {
					v.(map[string]any)["statistics"] = map[string]any{"episodeFileCount": files, "totalEpisodeCount": 2, "sizeOnDisk": size}
				}
				for _, ep := range l.episodes {
					ep["hasFile"] = ep["seasonNumber"] == 1 && ep["episodeNumber"] == number
				}
			}
			setEpisode(tc.before)
			s.InvalidateAvailabilityDigests(response.InstanceID)
			beforeKey, err := s.DiscordObservationKey(ctx, response.RequestID)
			if err != nil || beforeKey == "" {
				t.Fatalf("initial key: %q %v", beforeKey, err)
			}
			before, err := s.DiscordAvailability(ctx, response.RequestID, false)
			if err != nil {
				t.Fatal(err)
			}
			setEpisode(tc.after)
			// Simulate a series-digest expiry while a delivery's 10-second
			// episode snapshot is still cached. No webhook was received.
			s.libraryCache.Delete("series-availability:" + response.InstanceID)
			afterKey, err := s.DiscordObservationKey(ctx, response.RequestID)
			if err != nil || (afterKey == beforeKey) != tc.sameKey {
				t.Fatalf("changed library key: same=%v err=%v", afterKey == beforeKey, err)
			}
			cached, err := s.DiscordAvailability(ctx, response.RequestID, false)
			if err != nil || len(cached.Units) != len(before.Units) || (len(cached.Units) > 0 && cached.Units[0] != before.Units[0]) {
				t.Fatalf("fixture did not retain an older episode snapshot: %+v %v", cached, err)
			}
			fresh, err := s.DiscordAvailability(ctx, response.RequestID, true)
			if err != nil || len(fresh.Units) != 1 || fresh.Units[0].Label != fmt.Sprintf("S01E%02d", tc.after) {
				t.Fatalf("fresh observation missed the episode: %+v %v", fresh, err)
			}
		})
	}
}
