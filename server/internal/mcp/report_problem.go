package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/contentpolicy"
	"github.com/windoze95/cantinarr-server/internal/request"
)

const toolReportProblem = "report_problem"

// ErrReportLibraryForbidden refuses a report against a library the reporter
// cannot see. The text reaches requesters, so it names no instance.
var ErrReportLibraryForbidden = errors.New("that library is not available to you")

// ErrReportingOff refuses a report while an administrator has reporting off.
var ErrReportingOff = errors.New("problem reporting is turned off on this server")

// ProblemReport is one problem with a title, as the person described it.
// Details and Title are untrusted text.
type ProblemReport struct {
	InstanceID    string
	MediaType     string
	TmdbID        int
	ForeignID     string
	BookFormat    string
	SeasonNumber  int
	EpisodeNumber int
	Category      string
	Details       string
	Title         string
}

// ProblemReporter files a report through the same intake as the app's "Report
// a problem" sheet. remediation.Service implements it; the interface lives here
// for the same import-cycle reason as IssueStore.
type ProblemReporter interface {
	// ReportingAllowed reports whether people may report problems right now.
	ReportingAllowed() bool
	// ReportProblem records the report for userID and returns its status. It
	// checks the switches and the library again, because looking up the title
	// took time.
	ReportProblem(userID int64, report ProblemReport) (status string, err error)
}

// SetProblemReporter wires report intake. Without it, report_problem answers
// that reporting is off.
func (s *ToolServer) SetProblemReporter(reporter ProblemReporter) {
	s.problemReporter = reporter
}

func (s *ToolServer) reportingAllowed() bool {
	return s.problemReporter != nil && s.problemReporter.ReportingAllowed()
}

// CanReportProblems reports whether report_problem works for this role right
// now, so a chat offers it only then.
func (s *ToolServer) CanReportProblems(role string) bool {
	return s.reportingAllowed() && s.IsToolEnabled(toolReportProblem) && reportProblemTool.AllowedForRole(role)
}

var problemCategories = []string{"wrong_content", "bad_copy", "wrong_audio", "other"}

var reportProblemTool = Tool{
	Name:        toolReportProblem,
	Permission:  auth.PermissionMediaRequest,
	Description: "Report a problem with a title that is in the library or already requested, so the server's administrator can look at it: the wrong movie or episode plays, a bad or broken copy, the wrong or a missing audio language, missing subtitles, or a request that is stuck. This is the same report as the app's \"Report a problem\" button. Use it only when the user says something is wrong with a title. It files a report; it fixes nothing by itself.",
	InputSchema: map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"media_type": map[string]interface{}{
				"type":        "string",
				"enum":        []string{"movie", "tv", "book", "music"},
				"description": "Whether this is a movie, TV show, book, or album",
			},
			"title": map[string]interface{}{
				"type":        "string",
				"description": "The exact title from the search result the ID came from",
			},
			"tmdb_id": map[string]interface{}{
				"type":        "integer",
				"minimum":     1,
				"description": "Movies/TV: the TMDB ID from search_movies or search_tv_shows",
			},
			"foreign_id": map[string]interface{}{
				"type":        "string",
				"description": "Book/music only: the foreign_book_id from search_books or foreign_album_id from search_music",
			},
			"book_format": map[string]interface{}{
				"type":        "string",
				"enum":        []string{"ebook", "audiobook"},
				"description": "Book only: the affected format when the library has both",
			},
			"affected": map[string]interface{}{
				"type":        "string",
				"description": "What is affected. TV show: \"S02E04\" for season 2 episode 4, \"S02\" for the whole of season 2, or \"all\" for the whole show. Movie, book, or album: \"all\".",
			},
			"category": map[string]interface{}{
				"type":        "string",
				"enum":        problemCategories,
				"description": "wrong_content: the wrong movie or episode plays. bad_copy: broken, incomplete, or poor quality. wrong_audio: the wrong or a missing audio language. other: anything else, including subtitles.",
			},
			"details": map[string]interface{}{
				"type":        "string",
				"description": "What the user expected and what happened, in their own words. Add nothing they did not say.",
			},
			"instance_id": map[string]interface{}{
				"type":        "string",
				"description": "Optional library the problem is in, from get_request_options' libraries. Omit for the user's default library.",
			},
		},
		"required": []string{"media_type", "title", "affected", "category", "details"},
	},
}

func init() {
	toolDefinitions = append(toolDefinitions, reportProblemTool)
}

func (s *ToolServer) reportProblem(ctx context.Context, input json.RawMessage, userID int64, policy *contentpolicy.Policy) (*ToolResult, error) {
	var params struct {
		MediaType  string `json:"media_type"`
		Title      string `json:"title"`
		TmdbID     int    `json:"tmdb_id"`
		ForeignID  string `json:"foreign_id"`
		BookFormat string `json:"book_format"`
		Affected   string `json:"affected"`
		Category   string `json:"category"`
		Details    string `json:"details"`
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	const reportingOff = "Problem reporting is turned off on this server."
	if !s.reportingAllowed() {
		return notReported(reportingOff), nil
	}
	if userID <= 0 || s.request == nil || s.registry == nil {
		return notReported("A report needs a signed-in person."), nil
	}

	report := ProblemReport{
		InstanceID: strings.TrimSpace(params.InstanceID),
		MediaType:  params.MediaType,
		TmdbID:     params.TmdbID,
		ForeignID:  strings.TrimSpace(params.ForeignID),
		Category:   params.Category,
		Details:    strings.TrimSpace(params.Details),
		Title:      strings.TrimSpace(params.Title),
	}
	if refusal := validateProblemReport(report); refusal != "" {
		return notReported(refusal), nil
	}
	if report.MediaType == "tv" {
		var ok bool
		if report.SeasonNumber, report.EpisodeNumber, ok = parseAffected(params.Affected); !ok {
			return notReported("For a TV show, affected must be like \"S02E04\", \"S02\", or \"all\". Take it from what the user said, or ask which season and episode."), nil
		}
	}
	if report.MediaType == "book" {
		report.BookFormat = strings.TrimSpace(params.BookFormat)
	}

	serviceType := map[string]string{"movie": "radarr", "tv": "sonarr", "book": "chaptarr", "music": "lidarr"}[report.MediaType]
	if report.InstanceID == "" {
		instanceID, err := s.registry.EffectiveDefaultInstanceID(userID, serviceType)
		if err != nil {
			return nil, err
		}
		if instanceID == "" {
			return notReported("This account has no library for that kind of title."), nil
		}
		report.InstanceID = instanceID
	}

	if report.MediaType == "movie" || report.MediaType == "tv" {
		title, refusal, err := s.verifyReportedTitle(ctx, report, policy)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			return notReported(refusal), nil
		}
		report.Title = title

		status, err := s.request.GetUserStatus(userID, report.TmdbID, report.MediaType, report.InstanceID)
		if errors.Is(err, request.ErrArrInstanceForbidden) {
			return notReported("That library is not available to this account."), nil
		}
		if err != nil {
			return nil, err
		}
		// An unreadable library is no reason to refuse: that may be the problem.
		known := status.StatusKnown == nil || *status.StatusKnown
		if known && (status.Status == request.StatusUnavailable || status.Status == request.StatusDenied) {
			return notReported(fmt.Sprintf("%q is not in the library and has no open request, so there is no copy to report.", report.Title)), nil
		}
	}

	status, err := s.problemReporter.ReportProblem(userID, report)
	if errors.Is(err, ErrReportLibraryForbidden) {
		return notReported("That library is not available to this account."), nil
	}
	if errors.Is(err, ErrReportingOff) {
		return notReported(reportingOff), nil
	}
	if err != nil {
		return nil, err
	}
	affected := "all"
	switch {
	case report.EpisodeNumber > 0:
		affected = fmt.Sprintf("S%02dE%02d", report.SeasonNumber, report.EpisodeNumber)
	case report.SeasonNumber > 0:
		affected = fmt.Sprintf("S%02d", report.SeasonNumber)
	}
	data, _ := json.Marshal(struct {
		Reported bool   `json:"reported"`
		Title    string `json:"title"`
		Affected string `json:"affected"`
		Status   string `json:"status"`
		Note     string `json:"note"`
	}{
		true, report.Title, affected, status,
		"The report is saved for the administrator. Nothing is fixed yet. A follow-up question may arrive in the app, on the report.",
	})
	return &ToolResult{Text: string(data), StructuredData: reportOutcome{Reported: true}}, nil
}

// reportOutcome lets the chat loop see whether a report exists without reading
// the text written for the model. It is not sent to the app.
type reportOutcome struct {
	Reported bool `json:"reported"`
}

// notReported leads with the outcome: a model that reads only the start of a
// refusal must not tell the user that a report was made.
func notReported(reason string) *ToolResult {
	return &ToolResult{Text: "NOT REPORTED. " + reason, StructuredData: reportOutcome{}}
}

var affectedPattern = regexp.MustCompile(`^S(\d{1,4})(?:E(\d{1,4}))?$`)

// parseAffected reads the scope of a TV report. It is one compact field because
// smaller models drop an optional episode number and file the whole season.
// Season 0 alone is refused: reports store it as the whole show, so only an
// exact special can be named there.
func parseAffected(value string) (season, episode int, ok bool) {
	value = strings.ToUpper(strings.Join(strings.Fields(value), ""))
	if value == "ALL" {
		return 0, 0, true
	}
	match := affectedPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, 0, false
	}
	season, _ = strconv.Atoi(match[1])
	if match[2] == "" {
		return season, 0, season > 0
	}
	episode, _ = strconv.Atoi(match[2])
	return season, episode, episode > 0
}

// validateProblemReport returns what the model must correct, or "".
func validateProblemReport(report ProblemReport) string {
	switch report.MediaType {
	case "movie", "tv":
		if report.TmdbID <= 0 {
			return "A movie/TV report needs the tmdb_id from search results."
		}
	case "book":
		if report.ForeignID == "" {
			return "A book report needs the foreign_id from search_books."
		}
	case "music":
		if report.ForeignID == "" {
			return "A music report needs the foreign_id from search_music."
		}
	default:
		return "media_type must be movie, tv, book, or music."
	}
	if !slices.Contains(problemCategories, report.Category) {
		return "category must be one of " + strings.Join(problemCategories, ", ") + "."
	}
	if report.Details == "" {
		return "Ask the user what is wrong and pass it as details."
	}
	return ""
}

// verifyReportedTitle checks that the ID and the title name the same thing, so
// an ID the model made up cannot file a report against another title. It
// returns the catalog's own title. Without TMDB there is nothing to check
// against and the given title stands.
func (s *ToolServer) verifyReportedTitle(ctx context.Context, report ProblemReport, policy *contentpolicy.Policy) (title, refusal string, err error) {
	if s.creds == nil {
		return report.Title, "", nil
	}
	client := s.creds.TMDB()
	if client == nil {
		return report.Title, "", nil
	}
	var candidate contentpolicy.Candidate
	if report.MediaType == "movie" {
		movie, err := client.GetMovieDetails(report.TmdbID)
		if err != nil {
			return "", "", err
		}
		title = movie.Title
		candidate = contentpolicy.Candidate{MediaType: contentpolicy.MediaMovie, TMDBID: movie.ID, Adult: movie.Adult, GenreIDs: movie.GenreIDs()}
	} else {
		tv, err := client.GetTVDetails(report.TmdbID)
		if err != nil {
			return "", "", err
		}
		title = tv.Name
		candidate = contentpolicy.Candidate{MediaType: contentpolicy.MediaTV, TMDBID: tv.ID, Adult: tv.Adult, GenreIDs: tv.GenreIDs()}
	}
	allowed, err := s.allowsTitle(ctx, policy, candidate)
	if err != nil {
		return "", "", err
	}
	if !allowed {
		return "", titleNotAvailableText, nil
	}
	if reason := displayMediaMismatch(report.Title, "", title, ""); reason != "" {
		return "", "The tmdb_id and title do not belong together (" + reason + "). Search for the title and copy both from the result.", nil
	}
	return title, "", nil
}
