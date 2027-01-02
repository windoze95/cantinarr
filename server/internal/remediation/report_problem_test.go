package remediation

import (
	"errors"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/mcp"
)

func switchReporting(t *testing.T, svc *Service, enabled, allow bool) {
	t.Helper()
	settings := svc.Settings()
	settings.Enabled, settings.AllowReporting = enabled, allow
	if _, err := svc.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
}

// The chat's report is the same row the app's sheet creates, including the
// duplicate rule, and it follows both of the administrator's switches.
func TestReportProblemUsesTheUserIssueIntake(t *testing.T) {
	svc, _, reporterID := setupTestService(t)
	switchReporting(t, svc, true, true)
	report := mcp.ProblemReport{InstanceID: testSonarrInstanceID, MediaType: "tv", TmdbID: 42, SeasonNumber: 2,
		EpisodeNumber: 4, Category: CategoryWrongAudio, Details: "Only Dutch audio.", Title: "Some Show"}

	status, err := svc.ReportProblem(reporterID, report)
	if err != nil || status != IssueObserving {
		t.Fatalf("ReportProblem = %q, %v", status, err)
	}
	same, err := svc.CreateUserIssue(reporterID, &CreateIssueRequest{InstanceID: testSonarrInstanceID, MediaType: "tv",
		TmdbID: 42, SeasonNumber: 2, EpisodeNumber: 4, Category: CategoryWrongAudio, Reason: "Again."})
	if err != nil {
		t.Fatal(err)
	}
	issue, err := svc.GetIssue(same.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Occurrences != 2 || issue.Source != SourceUser || issue.Detail != "Only Dutch audio." || issue.Title != "Some Show" {
		t.Fatalf("issue = %+v, want the chat's report bumped by the sheet's", issue)
	}

	stranger := seedUser(t, svc.db, "stranger")
	if _, err := svc.ReportProblem(stranger, report); !errors.Is(err, mcp.ErrReportLibraryForbidden) {
		t.Fatalf("report outside the reporter's libraries = %v", err)
	}
}

func TestReportingAllowedNeedsBothSwitches(t *testing.T) {
	svc, _, _ := setupTestService(t)
	for _, tc := range []struct{ enabled, allow, want bool }{
		{true, true, true}, {true, false, false}, {false, true, false},
	} {
		switchReporting(t, svc, tc.enabled, tc.allow)
		if got := svc.ReportingAllowed(); got != tc.want {
			t.Errorf("enabled=%t allow=%t: allowed = %t, want %t", tc.enabled, tc.allow, got, tc.want)
		}
	}
}

// Looking up the title takes time. A switch turned off meanwhile still counts.
func TestReportProblemRefusesOnceReportingIsOff(t *testing.T) {
	svc, _, reporterID := setupTestService(t)
	switchReporting(t, svc, true, false)
	status, err := svc.ReportProblem(reporterID, mcp.ProblemReport{InstanceID: testSonarrInstanceID, MediaType: "tv",
		TmdbID: 42, Category: CategoryWrongAudio, Details: "No sound.", Title: "Some Show"})
	if !errors.Is(err, mcp.ErrReportingOff) {
		t.Fatalf("ReportProblem with reporting off = %q, %v", status, err)
	}
}
