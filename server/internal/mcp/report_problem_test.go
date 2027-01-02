package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/credentials"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/request"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

type recordingReporter struct {
	allowed bool
	err     error
	userID  int64
	reports []ProblemReport
}

func (r *recordingReporter) ReportingAllowed() bool { return r.allowed }

func (r *recordingReporter) ReportProblem(userID int64, report ProblemReport) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	r.userID = userID
	r.reports = append(r.reports, report)
	return "observing", nil
}

// reportHarness is one requester with one granted Radarr that holds Fight Club
// (550) and knows nothing of Heat (949).
func reportHarness(t *testing.T) (*ToolServer, *recordingReporter, string, CallContext) {
	t.Helper()
	serve := func(routes map[string]string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if body, ok := routes[r.URL.Path]; ok {
				_, _ = w.Write([]byte(body))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	arrURL := serve(map[string]string{
		"/api/v3/movie": `[{"id":1,"title":"Fight Club","tmdbId":550,"hasFile":true,"monitored":true}]`,
		"/api/v3/queue": `{"page":1,"pageSize":100,"totalRecords":0,"records":[]}`,
	})
	tmdbURL := serve(map[string]string{
		"/movie/550": `{"id":550,"title":"Fight Club","release_date":"1999-10-15"}`,
		"/movie/949": `{"id":949,"title":"Heat","release_date":"1995-12-15"}`,
	})

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.Exec("INSERT INTO users (id, username, password_hash, role) VALUES (7, 'requester', '', 'user')"); err != nil {
		t.Fatal(err)
	}
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x24}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store := instance.NewStore(database, cipher)
	inst := &instance.Instance{ServiceType: "radarr", Name: "Movies", URL: arrURL, APIKey: "key", IsDefault: true}
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGrants(7, map[string][]string{"radarr": {inst.ID}}); err != nil {
		t.Fatal(err)
	}
	creds := credentials.NewRegistry(database, nil,
		credentials.WithDefaultTMDBToken("test-token"), credentials.WithTMDBBaseURL(tmdbURL))
	registry := instance.NewRegistry(store)
	server := NewToolServer(creds, request.NewService(database, registry, nil, nil), registry, nil)
	server.SetCallAuthorizer(func(_ context.Context, callCtx CallContext) (string, error) { return callCtx.Role, nil })
	reporter := &recordingReporter{allowed: true}
	server.SetProblemReporter(reporter)
	return server, reporter, inst.ID, CallContext{UserID: 7, Role: auth.RoleUser, DeviceID: "device", Origin: OriginInteractiveChat}
}

func callReport(t *testing.T, server *ToolServer, callCtx CallContext, input string) string {
	t.Helper()
	result, err := server.ExecuteTool(context.Background(), "report_problem", json.RawMessage(input), callCtx)
	if err != nil {
		t.Fatalf("report_problem(%s): %v", input, err)
	}
	return result.Text
}

func TestReportProblemFilesTheCallersReport(t *testing.T) {
	server, reporter, instanceID, callCtx := reportHarness(t)
	text := callReport(t, server, callCtx,
		`{"media_type":"movie","title":"fight club","tmdb_id":550,"category":"wrong_audio","details":" Only Dutch audio, I expected English. "}`)
	want := ProblemReport{InstanceID: instanceID, MediaType: "movie", TmdbID: 550, Category: "wrong_audio",
		Details: "Only Dutch audio, I expected English.", Title: "Fight Club"}
	if reporter.userID != 7 || len(reporter.reports) != 1 || !reflect.DeepEqual(reporter.reports[0], want) {
		t.Fatalf("filed %+v for user %d, want %+v", reporter.reports, reporter.userID, want)
	}
	if !strings.Contains(text, `"reported":true`) || !strings.Contains(text, "Nothing is fixed yet") {
		t.Fatalf("result = %q", text)
	}
}

func TestReportProblemRefusesWithoutFiling(t *testing.T) {
	const ok = `"category":"bad_copy","details":"It stops halfway."`
	for _, tc := range []struct{ name, input, want string }{
		{"made-up id", `{"media_type":"movie","title":"Heat","tmdb_id":550,` + ok + `}`, "do not belong together"},
		{"not in the library", `{"media_type":"movie","title":"Heat","tmdb_id":949,` + ok + `}`, "not in the library"},
		{"no id", `{"media_type":"movie","title":"Fight Club",` + ok + `}`, "needs the tmdb_id"},
		{"no details", `{"media_type":"movie","title":"Fight Club","tmdb_id":550,"category":"other","details":" "}`, "Ask the user what is wrong"},
		{"unknown category", `{"media_type":"movie","title":"Fight Club","tmdb_id":550,"category":"slow","details":"x"}`, "category must be"},
		{"show without scope", `{"media_type":"tv","title":"Show","tmdb_id":1,` + ok + `}`, "affected must be like"},
		{"season that is not a number", `{"media_type":"tv","title":"Show","tmdb_id":1,"affected":"latest",` + ok + `}`, "affected must be like"},
		{"no library of that kind", `{"media_type":"tv","title":"Show","tmdb_id":1,"affected":"all",` + ok + `}`, "no library for that kind"},
		{"another library", `{"media_type":"movie","title":"Fight Club","tmdb_id":550,"instance_id":"someone-elses",` + ok + `}`, "not available to this account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, reporter, _, callCtx := reportHarness(t)
			text := callReport(t, server, callCtx, tc.input)
			if !strings.Contains(text, tc.want) || !strings.HasPrefix(text, "NOT REPORTED. ") {
				t.Errorf("result = %q, want %q", text, tc.want)
			}
			if len(reporter.reports) != 0 {
				t.Errorf("filed %+v", reporter.reports)
			}
		})
	}
}

func TestReportProblemFollowsTheAdministratorsSwitches(t *testing.T) {
	const input = `{"media_type":"movie","title":"Fight Club","tmdb_id":550,"category":"other","details":"No subtitles."}`
	server, reporter, _, callCtx := reportHarness(t)
	if caps, err := server.ChatCapabilities(context.Background(), callCtx); err != nil || !caps.ReportProblems {
		t.Fatalf("capabilities = %+v (%v), want reporting offered", caps, err)
	}

	reporter.allowed = false
	if text := callReport(t, server, callCtx, input); !strings.Contains(text, "turned off") {
		t.Fatalf("reporting off = %q", text)
	}
	if caps, err := server.ChatCapabilities(context.Background(), callCtx); err != nil || caps.ReportProblems {
		t.Fatalf("capabilities = %+v (%v), want reporting hidden", caps, err)
	}

	reporter.allowed = true
	reporter.err = ErrReportLibraryForbidden
	if text := callReport(t, server, callCtx, input); !strings.Contains(text, "not available to this account") {
		t.Fatalf("forbidden library = %q", text)
	}
	reporter.err = ErrReportingOff
	if text := callReport(t, server, callCtx, input); !strings.HasPrefix(text, "NOT REPORTED. ") || !strings.Contains(text, "turned off") {
		t.Fatalf("reporting turned off during the call = %q", text)
	}
	reporter.err = errors.New("database is locked")
	if _, err := server.ExecuteTool(context.Background(), "report_problem", json.RawMessage(input), callCtx); err == nil {
		t.Fatal("a report that was not saved must not read as success")
	}
	if len(reporter.reports) != 0 {
		t.Fatalf("filed %+v", reporter.reports)
	}
}

func TestParseAffected(t *testing.T) {
	for _, tc := range []struct {
		value           string
		season, episode int
		ok              bool
	}{
		{"S02E04", 2, 4, true}, {"s2e4", 2, 4, true}, {" S02 E04 ", 2, 4, true}, {"S02", 2, 0, true},
		{"all", 0, 0, true}, {"S00E03", 0, 3, true},
		{"S00", 0, 0, false}, {"S02E00", 2, 0, false}, {"E04", 0, 0, false}, {"", 0, 0, false}, {"season 2", 0, 0, false},
	} {
		season, episode, ok := parseAffected(tc.value)
		if ok != tc.ok || (ok && (season != tc.season || episode != tc.episode)) {
			t.Errorf("parseAffected(%q) = %d, %d, %t", tc.value, season, episode, ok)
		}
	}
}
