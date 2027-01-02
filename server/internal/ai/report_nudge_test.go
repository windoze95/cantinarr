package ai

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/credentials"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/mcp"
)

// reportSwitch is a problem reporter of which only the switch is asked.
type reportSwitch bool

func (on reportSwitch) ReportingAllowed() bool { return bool(on) }

func (reportSwitch) ReportProblem(int64, mcp.ProblemReport) (string, error) {
	return "", errors.New("not reached")
}

func TestReportWatchDecisionTable(t *testing.T) {
	const claim = "I've reported this to the administrator."
	filed := map[string]any{"reported": true}
	refused := map[string]any{"reported": false}

	for _, tc := range []struct {
		name    string
		role    string
		results []any
		text    string
		want    bool
	}{
		{"claim without a report", auth.RoleUser, nil, claim, true},
		{"claim after a refused report", auth.RoleUser, []any{refused}, claim, true},
		{"claim after a filed report", auth.RoleUser, []any{refused, filed}, claim, false},
		{"Dutch claim", auth.RoleUser, nil, "Ik heb dit gemeld bij de beheerder.", true},
		{"French claim", auth.RoleUser, nil, "J'ai signalé le problème.", true},
		{"Chinese claim", auth.RoleUser, nil, "我已经报告了这个问题。", true},
		{"question instead of a claim", auth.RoleUser, nil, "Which season and episode is it?", false},
		{"offer instead of a claim", auth.RoleUser, nil, "I can report a problem for you.", false},
		{"administrator", auth.RoleAdmin, nil, claim, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCarouselWatch(tc.role, true)
			for _, result := range tc.results {
				w.observe(reportProblemTool, result)
			}
			if got := w.shouldNudge(tc.text); got != tc.want {
				t.Fatalf("shouldNudge = %t, want %t", got, tc.want)
			}
			if !tc.want {
				return
			}
			if got := w.markNudged(tc.text, &StreamCallbacks{}); got != reportNudge {
				t.Fatalf("markNudged returned %q", got)
			}
			if w.shouldNudge(tc.text) {
				t.Fatal("second shouldNudge = true, want false (nudge is one-time)")
			}
		})
	}

	t.Run("a complaint that was reported owes no carousel", func(t *testing.T) {
		w := newCarouselWatch(auth.RoleUser, true)
		w.observe("search_movies", []mcp.MediaResultItem{{ID: 101, Title: "Dune Part Three", MediaType: "movie"}})
		w.observe(reportProblemTool, filed)
		if w.shouldNudge(claim) {
			t.Fatal("shouldNudge = true after a filed report")
		}
	})
}

// Text after the reminder is shown only when the report the user was promised
// turned out not to exist.
func TestReportNudgeShowsOnlyAFailedReport(t *testing.T) {
	for _, tc := range []struct {
		name  string
		calls bool
		filed bool
		want  string
	}{
		{"no call", false, false, ""},
		{"filed", true, true, ""},
		{"refused", true, false, "\n\nIt was not reported."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var shown string
			cb := StreamCallbacks{OnText: func(text string) { shown += text }}
			w := newCarouselWatch(auth.RoleUser, true)
			w.markNudged("I reported it.", &cb)
			if tc.calls {
				cb.OnToolStart(reportProblemTool, "")
				w.observe(reportProblemTool, map[string]any{"reported": tc.filed})
			}
			cb.OnText("It was not ")
			cb.OnText("reported.")
			if shown != tc.want {
				t.Fatalf("shown = %q, want %q", shown, tc.want)
			}
		})
	}
}

// The live failure this pins down: a local model answered a complaint with "I
// reported it" and never called report_problem.
func TestOpenAIInteractiveLoopNudgesClaimedReport(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	// Nothing but the switch is wired, so the tool refuses.
	toolServer := mcp.NewToolServer(credentials.NewRegistry(database, nil), nil, nil, nil)
	toolServer.SetProblemReporter(reportSwitch(true))
	toolServer.SetCallAuthorizer(func(_ context.Context, callCtx mcp.CallContext) (string, error) { return callCtx.Role, nil })

	var requests atomic.Int32
	openAIServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch requests.Add(1) {
		case 1:
			writeNudgeTextSSE(w, "leg1", "I've reported it to the administrator.")
		case 2:
			if !strings.Contains(string(body), "you did not call report_problem") {
				t.Errorf("second request did not carry the nudge: %s", body)
			}
			writeNudgeToolCallSSE(w, "leg2", "report_problem",
				`{"media_type":"movie","title":"Dune","tmdb_id":1,"affected":"all","category":"wrong_audio","details":"No sound"}`)
		case 3:
			if !strings.Contains(string(body), "NOT REPORTED.") {
				t.Errorf("third request is missing the refusal: %s", body)
			}
			writeNudgeTextSSE(w, "leg3", "Sorry, it was not reported after all.")
		default:
			t.Errorf("unexpected extra model request #%d", requests.Load())
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(openAIServer.Close)
	t.Setenv("OPENAI_BASE_URL", openAIServer.URL+"/v1")

	var streamed strings.Builder
	_, err = NewOpenAIService("secret", "local-test", "", "", toolServer).SendMessage(
		context.Background(), transcript{textTranscriptMessage(agentRoleUser, "Dune has no sound")},
		ChatContext{UserID: 7, Role: auth.RoleUser},
		StreamCallbacks{OnText: func(text string) { streamed.WriteString(text) }},
	)
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if got := requests.Load(); got != 3 {
		t.Fatalf("model requests = %d, want 3 (claim, nudged tool, correction)", got)
	}
	if want := "I've reported it to the administrator.\n\nSorry, it was not reported after all."; streamed.String() != want {
		t.Fatalf("streamed = %q, want %q", streamed.String(), want)
	}
}

// Nobody reads what the model says after the silent poster reminder, so a claim
// there is no promise to the user and not worth another model call.
func TestReportWatchIgnoresTextNobodySaw(t *testing.T) {
	w := newCarouselWatch(auth.RoleUser, true)
	w.observe("search_movies", []mcp.MediaResultItem{{ID: 101, Title: "Dune Part Three", MediaType: "movie"}})
	cb := StreamCallbacks{OnText: func(string) {}}
	if !w.shouldNudge("Try Dune Part Three.") {
		t.Fatal("the poster reminder is gone")
	}
	w.markNudged("Try Dune Part Three.", &cb)
	if w.shouldNudge("Noted.") {
		t.Fatal("shouldNudge = true for text the user never saw")
	}
}

// With reporting off there is nothing a reminder could make true. The
// instructions say so instead of telling the model to report.
func TestChatOffersNoReportsWhileTheyAreOff(t *testing.T) {
	for _, tc := range []struct {
		name          string
		allowed, tool bool
	}{{"reporting turned off", false, true}, {"tool turned off", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			database, err := db.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { database.Close() })
			toolServer := mcp.NewToolServer(credentials.NewRegistry(database, nil), nil, nil, nil)
			toolServer.SetProblemReporter(reportSwitch(tc.allowed))
			if err := toolServer.SetToolEnabled(reportProblemTool, tc.tool); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			openAIServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "call report_problem") {
					t.Error("the model is told to report")
				}
				if !strings.Contains(string(body), "You cannot report problems or pass anything on") {
					t.Error("the model is not told that it cannot report")
				}
				requests.Add(1)
				writeNudgeTextSSE(w, "leg", "Noted. Please tell the administrator.")
			}))
			t.Cleanup(openAIServer.Close)
			t.Setenv("OPENAI_BASE_URL", openAIServer.URL+"/v1")
			if _, err := NewOpenAIService("secret", "local-test", "", "", toolServer).SendMessage(
				context.Background(), transcript{textTranscriptMessage(agentRoleUser, "Dune has no sound")},
				ChatContext{UserID: 7, Role: auth.RoleUser}, StreamCallbacks{OnText: func(string) {}},
			); err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("model requests = %d, want 1", got)
			}
		})
	}
}
