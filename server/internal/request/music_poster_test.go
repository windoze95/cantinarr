package request

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/windoze95/cantinarr-server/internal/musicdiscovery"
)

type notificationArtworkCatalog struct {
	musicdiscovery.Catalog
	artwork func(context.Context, string) ([]byte, error)
}

func (c notificationArtworkCatalog) Artwork(ctx context.Context, id string) ([]byte, error) {
	return c.artwork(ctx, id)
}

func TestDiscordMusicPosterUsesPublicCatalogArtwork(t *testing.T) {
	const album = "11111111-1111-4111-8111-111111111111"
	const cover = "https://coverartarchive.org/release-group/" + album + "/front-500"
	for _, tc := range []struct {
		name, id, want         string
		result                 []byte
		err                    error
		wait, libraryIsCatalog bool
		wantCalls              int
	}{
		{name: "matched album", id: album, result: []byte("validated image"), want: cover, wantCalls: 1},
		{name: "absent artwork", id: album, wantCalls: 1},
		{name: "invalid provider image", id: album, err: errors.New("invalid artwork response"), wantCalls: 1},
		{name: "provider failure", id: album, err: errors.New("provider unavailable"), wantCalls: 1},
		{name: "slow provider", id: album, wait: true, wantCalls: 1},
		{name: "malformed identity", id: album + "?token=synthetic", result: []byte("validated image")},
		{name: "URL is also library origin", id: album, libraryIsCatalog: true, result: []byte("validated image")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			library := &fakeLidarr{albums: fmt.Sprintf(`[{
				"id":7,"foreignAlbumId":%q,"statistics":{"trackCount":2,"trackFileCount":2},
				"images":[{"remoteUrl":"https://invalid.example/cover?token=synthetic","url":"/MediaCover/7/cover.jpg"}]
			}]`, tc.id)}
			upstream := httptest.NewServer(library.handler(t))
			defer upstream.Close()
			s, uid, instanceID := newLidarrMusicTestService(t, upstream.URL)
			id := seedDiscordRequest(t, s, uid, instanceID, "music", tc.id, "", 7)
			view, err := s.DiscordAvailability(context.Background(), id, false)
			if err != nil || len(view.Units) != 1 || view.Subject.ForeignID != tc.id {
				t.Fatalf("album availability: %+v, %v", view, err)
			}
			if tc.libraryIsCatalog {
				if _, err := s.db.Exec(`UPDATE service_instances SET url='https://CoverArtArchive.org.' WHERE id=?`, instanceID); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			s.MusicCatalog = notificationArtworkCatalog{artwork: func(ctx context.Context, id string) ([]byte, error) {
				calls++
				if id != tc.id {
					t.Errorf("artwork lookup for %q, want %q", id, tc.id)
				}
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > posterLookupBudget {
					t.Fatalf("lookup exceeded the poster deadline: %v", deadline)
				}
				if tc.wait {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return tc.result, tc.err
			}}
			if tc.wait {
				budget := posterLookupBudget
				posterLookupBudget = 100 * time.Millisecond
				t.Cleanup(func() { posterLookupBudget = budget })
			}
			if got := s.DiscordPoster(context.Background(), view.Subject, view.Units, []int64{id}, ""); got != tc.want {
				t.Errorf("poster = %q, want %q", got, tc.want)
			}
			if calls != tc.wantCalls {
				t.Errorf("catalog lookups = %d, want %d", calls, tc.wantCalls)
			}
		})
	}
}
