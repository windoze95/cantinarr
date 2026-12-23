package request

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

const fixtureMovieProfiles = `[{"id":1,"name":"4K"},{"id":7,"name":"720p"},{"id":8,"name":"1080p"}]`
const fixtureMovieLookup = `[{"title":"Fight Club","tmdbId":550,"year":1999}]`

func movieProfileUser(t *testing.T, s *Service, name, role string) int64 {
	t.Helper()
	res, err := s.db.Exec(`INSERT INTO users(username,password_hash,role) VALUES (?,'',?)`, name, role)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMovieProfileRestrictionsScopePickerAndSubmission(t *testing.T) {
	primary := &fakeRadarr{profilesJSON: fixtureMovieProfiles, lookupJSON: fixtureMovieLookup}
	sibling := &fakeRadarr{profilesJSON: `[{"id":7,"name":"4K sibling"},{"id":1,"name":"720p sibling"}]`, lookupJSON: fixtureMovieLookup}
	s, requester, store, primaryID, siblingID := newTwoRadarrTestService(t, newFakeRadarrServer(t, primary).URL, newFakeRadarrServer(t, sibling).URL)
	admin := movieProfileUser(t, s, "admin", "admin")
	control := movieProfileUser(t, s, "unrestricted", "user")
	if err := store.SetUserGrants(control, map[string][]string{"radarr": {primaryID}}); err != nil {
		t.Fatal(err)
	}
	g := s.GetGlobalSettings()
	g.AllowQualityChoice = true
	g.DefaultQualityRadarr = 1
	if err := s.SetGlobalSettings(g); err != nil {
		t.Fatal(err)
	}
	if err := s.setMovieProfileSettings(requester, requester, primaryID, []int{7}); !errors.Is(err, ErrTVMatchAdmin) {
		t.Fatalf("non-admin set = %v", err)
	}
	if err := s.setMovieProfileSettings(admin, control, siblingID, []int{1}); !errors.Is(err, ErrArrInstanceForbidden) {
		t.Fatalf("unassigned set = %v", err)
	}
	if err := s.setMovieProfileSettings(admin, requester, siblingID, []int{8}); !errors.Is(err, errProfileNotAllowed) {
		t.Fatalf("profile from another instance accepted: %v", err)
	}
	if err := s.setMovieProfileSettings(admin, requester, primaryID, []int{8, 7, 8}); err != nil {
		t.Fatal(err)
	}
	if err := s.setMovieProfileSettings(admin, requester, siblingID, []int{1}); err != nil {
		t.Fatal(err)
	}
	editor, err := s.getMovieProfileSettings(admin, requester, primaryID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(editor.AllowedProfileIDs, []int{7, 8}) || editor.Profiles[0].Name != "4K" {
		t.Fatalf("admin editor = %+v", editor)
	}
	for _, tc := range []struct {
		user     int64
		instance string
		want     []QualityProfile
	}{
		{requester, "", []QualityProfile{{7, "720p"}, {8, "1080p"}}},
		{requester, siblingID, []QualityProfile{{1, "720p sibling"}}},
		{control, primaryID, []QualityProfile{{1, "4K"}, {7, "720p"}, {8, "1080p"}}},
	} {
		opts, err := s.GetRequestOptions(tc.user, false, "movie", tc.instance)
		if err != nil || !opts.CanChooseQuality || !reflect.DeepEqual(opts.QualityProfiles, tc.want) {
			t.Fatalf("options user %d library %q = %+v, %v", tc.user, tc.instance, opts, err)
		}
	}
	req := CreateRequest{MediaType: "movie", TmdbID: 550, QualityProfileID: 1}
	if _, err := s.CreateMediaRequest(requester, &req); !errors.Is(err, errProfileNotAllowed) {
		t.Fatalf("forged request = %v", err)
	}
	req.QualityProfileID, req.InstanceID = 7, siblingID
	if _, err := s.CreateMediaRequest(requester, &req); !errors.Is(err, errProfileNotAllowed) {
		t.Fatalf("borrowed ID = %v", err)
	}
	if primary.addBody != nil || sibling.addBody != nil {
		t.Fatal("a rejected request wrote to Radarr")
	}
	req.QualityProfileID, req.InstanceID = 0, ""
	if _, err := s.CreateMediaRequest(requester, &req); err != nil || primary.addBody["qualityProfileId"] != float64(7) {
		t.Fatalf("restricted default add = %v, %v", primary.addBody, err)
	}
	req.InstanceID = siblingID
	if _, err := s.CreateMediaRequest(requester, &req); err != nil || sibling.addBody["qualityProfileId"] != float64(1) {
		t.Fatalf("sibling default add = %v, %v", sibling.addBody, err)
	}
	req.InstanceID = primaryID
	if _, err := s.CreateMediaRequest(control, &req); err != nil || primary.addBody["qualityProfileId"] != float64(1) {
		t.Fatalf("unrestricted default add = %v, %v", primary.addBody, err)
	}
}

func TestMovieProfileRevocationKeepsPendingChoiceAndApproval(t *testing.T) {
	radarr := &fakeRadarr{profilesJSON: fixtureMovieProfiles, lookupJSON: fixtureMovieLookup}
	srv := newFakeRadarrServer(t, radarr)
	s, requester, _, library, _ := newTwoRadarrTestService(t, srv.URL, srv.URL)
	admin := movieProfileUser(t, s, "admin", "admin")
	g := s.GetGlobalSettings()
	g.RequireApproval, g.AllowQualityChoice = true, true
	if err := s.SetGlobalSettings(g); err != nil {
		t.Fatal(err)
	}
	set := func(ids ...int) {
		t.Helper()
		if err := s.setMovieProfileSettings(admin, requester, library, ids); err != nil {
			t.Fatal(err)
		}
	}
	set(7, 8)
	pending, err := s.CreateMediaRequest(requester, &CreateRequest{MediaType: "movie", TmdbID: 550, QualityProfileID: 8})
	if err != nil || pending.Status != StatusPending {
		t.Fatalf("submit = %+v, %v", pending, err)
	}
	id := pending.RequestID
	if _, err = s.ApproveRequest(admin, id, &DecisionOverride{QualityProfileID: 1}); !errors.Is(err, errProfileNotAllowed) {
		t.Fatalf("admin disallowed override = %v", err)
	}
	set(7)
	queued, err := s.ListPending()
	if err != nil || len(queued) != 1 || !queued[0].MovieProfileRestricted || queued[0].QualityProfileID != 8 ||
		len(queued[0].Delivery) != 1 || queued[0].Delivery[0].Code != movieProfileAttention {
		t.Fatalf("revoked approval row = %+v, %v", queued, err)
	}
	assertBlocked := func(result *CreateResponse, err error) {
		t.Helper()
		if err != nil || len(result.Delivery) != 1 || result.Delivery[0].State != "attention" || result.Delivery[0].Code != movieProfileAttention {
			t.Fatalf("blocked result = %+v, %v", result, err)
		}
		if radarr.addBody != nil || radarr.editorBody != nil || len(radarr.commands) != 0 {
			t.Fatal("revoked approval mutated Radarr")
		}
	}
	assertBlocked(s.ApproveRequest(admin, id, &DecisionOverride{QualityProfileID: 7}))
	assertBlocked(s.DeliveryAction(context.Background(), requester, id, "retry", ""))
	set(7, 8)
	restored, err := s.DeliveryAction(context.Background(), admin, id, "retry", "")
	if err != nil || restored.Status != StatusPending || restored.Delivery[0].State != "approval" || radarr.addBody != nil {
		t.Fatalf("restored retry must return to approval: %+v, %v", restored, err)
	}
	approved, err := s.ApproveRequest(admin, id, nil)
	if err != nil || approved.Status != StatusRequested || radarr.addBody["qualityProfileId"] != float64(8) {
		t.Fatalf("approved saved choice = %+v, add=%v, %v", approved, radarr.addBody, err)
	}
}

func TestMovieProfileRevokedAtMutationBoundary(t *testing.T) {
	radarr := &fakeRadarr{profilesJSON: fixtureMovieProfiles, lookupJSON: fixtureMovieLookup}
	handler := radarr.handler(t)
	var revoke func()
	var rootReads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/rootfolder" && rootReads.Add(1) == 3 {
			revoke()
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	s, requester, _, library, _ := newTwoRadarrTestService(t, srv.URL, srv.URL)
	admin := movieProfileUser(t, s, "admin", "admin")
	if err := s.setMovieProfileSettings(admin, requester, library, []int{7, 8}); err != nil {
		t.Fatal(err)
	}
	revoke = func() {
		if err := s.setMovieProfileSettings(admin, requester, library, []int{8}); err != nil {
			t.Errorf("revoke: %v", err)
		}
	}
	result, err := s.CreateMediaRequest(requester, &CreateRequest{MediaType: "movie", TmdbID: 550})
	if err != nil || len(result.Delivery) != 1 || result.Delivery[0].Code != movieProfileAttention || radarr.addBody != nil {
		t.Fatalf("mutation must stop: result=%+v add=%v err=%v", result, radarr.addBody, err)
	}
}

func TestExistingMovieProfileAtMutationBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name                string
		profileBeforeEditor int
		profileAfterEditor  int
		fileBeforeEditor    bool
		fileAfterEditor     bool
		revokeAfterEditor   bool
		wantEditor          bool
		wantSearch          bool
		wantCode            string
	}{
		{name: "profile changed before monitoring", profileBeforeEditor: 1, wantCode: movieProfileAttention},
		{name: "profile changed after monitoring", profileAfterEditor: 1, wantEditor: true, wantCode: movieProfileAttention},
		{name: "profile no longer exists", profileBeforeEditor: 9, wantCode: movieProfileAttention},
		{name: "still allowed after monitoring", profileAfterEditor: 8, wantEditor: true, wantSearch: true, wantCode: StatusRequested},
		{name: "file arrived before monitoring", profileBeforeEditor: 1, fileBeforeEditor: true, wantCode: StatusAvailable},
		{name: "file arrived after monitoring", profileAfterEditor: 1, fileAfterEditor: true, wantEditor: true, wantCode: StatusAvailable},
		{name: "requester grant revoked after admin approved", revokeAfterEditor: true, wantEditor: true, wantCode: "access_unavailable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeRadarr{
				libraryJSON:  `[{"id":12,"tmdbId":550,"title":"Fight Club","qualityProfileId":7}]`,
				profilesJSON: fixtureMovieProfiles,
			}
			fallback := f.handler(t)
			var revoke func()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/api/v3/movie/12" {
					profile, hasFile := tt.profileBeforeEditor, tt.fileBeforeEditor
					if f.editorBody != nil {
						profile, hasFile = tt.profileAfterEditor, tt.fileAfterEditor
					}
					if profile == 0 {
						profile = 7
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"id":12,"tmdbId":550,"title":"Fight Club","qualityProfileId":%d,"hasFile":%t}`, profile, hasFile)
					return
				}
				fallback.ServeHTTP(w, r)
				if tt.revokeAfterEditor && r.Method == http.MethodPut && r.URL.Path == "/api/v3/movie/editor" {
					revoke()
				}
			}))
			t.Cleanup(srv.Close)
			s, requester, store, library, sibling := newTwoRadarrTestService(t, srv.URL, srv.URL)
			admin := movieProfileUser(t, s, "admin", "admin")
			settings := s.GetGlobalSettings()
			settings.RequireApproval, settings.AllowQualityChoice = true, true
			if err := s.SetGlobalSettings(settings); err != nil {
				t.Fatal(err)
			}
			if tt.profileBeforeEditor != 9 {
				if err := s.setMovieProfileSettings(admin, requester, library, []int{7, 8}); err != nil {
					t.Fatal(err)
				}
			}
			revoke = func() {
				if err := store.SetUserGrants(requester, map[string][]string{"radarr": {sibling}}); err != nil {
					t.Errorf("revoke requester grant: %v", err)
				}
			}
			pending, err := s.CreateMediaRequest(requester, &CreateRequest{
				MediaType: "movie", TmdbID: 550, InstanceID: library, QualityProfileID: 8,
			})
			if err != nil || pending.Status != StatusPending {
				t.Fatalf("submit = %+v, %v", pending, err)
			}
			approved, err := s.ApproveRequest(admin, pending.RequestID, nil)
			if err != nil || len(approved.Delivery) != 1 || approved.Delivery[0].Code != tt.wantCode {
				t.Fatalf("approve = %+v, %v; want delivery code %q", approved, err, tt.wantCode)
			}
			wantState := "complete"
			if tt.wantCode == movieProfileAttention || tt.wantCode == "access_unavailable" {
				wantState = "attention"
			}
			if approved.Delivery[0].State != wantState {
				t.Fatalf("delivery = %+v; want %s", approved.Delivery[0], wantState)
			}
			ids := []any{float64(12)}
			if f.addBody != nil || (f.editorBody != nil) != tt.wantEditor ||
				(tt.wantEditor && !reflect.DeepEqual(f.editorBody, map[string]any{"movieIds": ids, "monitored": true})) {
				t.Fatalf("unexpected Radarr writes: add=%v editor=%v", f.addBody, f.editorBody)
			}
			var commands []map[string]any
			if tt.wantSearch {
				commands = []map[string]any{{"name": "MoviesSearch", "movieIds": ids}}
			}
			if !reflect.DeepEqual(f.commands, commands) {
				t.Fatalf("commands = %v; want %v", f.commands, commands)
			}
			saved, _, err := s.loadRequest(pending.RequestID)
			if err != nil || saved.qualityProfileID != 8 || saved.instanceID != library {
				t.Fatalf("saved request changed: %+v, %v", saved, err)
			}
		})
	}
}
