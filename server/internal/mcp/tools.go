package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/bookdiscovery"
	"github.com/windoze95/cantinarr-server/internal/contentpolicy"
	"github.com/windoze95/cantinarr-server/internal/musicdiscovery"
	"github.com/windoze95/cantinarr-server/internal/request"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"github.com/windoze95/cantinarr-server/internal/tmdb"
)

var toolDefinitions = []Tool{
	{
		Name:        "search_movies",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Search TMDB for movies by title or keyword",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"query": map[string]interface{}{
					"type":        "string",
					"description": "Search query for movie titles",
				},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "search_movie_collections",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Search TMDB movie collections/franchises by title or keyword. Use this before answering movie franchise, series, saga, collection, count, or title-list questions such as \"how many Minions movies are there?\" so recent and upcoming installments are not missed.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"query": map[string]interface{}{
					"type":        "string",
					"description": "Franchise, collection, series, saga, or title keyword to search for",
				},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "search_tv_shows",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Search TMDB for TV shows by title or keyword",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"query": map[string]interface{}{
					"type":        "string",
					"description": "Search query for TV show titles",
				},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "get_trending",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Get trending movies and/or TV shows. Use media_type \"all\" for general trending, unspecified category requests, or when the user asks for both movies and shows/TV; it returns a balanced mixed list.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"media_type": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"movie", "tv", "all"},
					"description": "Type of media to get trending for. Use \"all\" for mixed movie/show requests.",
				},
				"time_window": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"day", "week"},
					"description": "Time window for trending results",
				},
			},
			"required": []string{"media_type", "time_window"},
		},
	},
	browseTitlesTool,
	{
		Name:        "get_movie_details",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Get detailed information about a specific movie",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"tmdb_id": map[string]interface{}{
					"type":        "integer",
					"description": "The TMDB ID of the movie",
				},
			},
			"required": []string{"tmdb_id"},
		},
	},
	{
		Name:        "get_tv_details",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Get detailed information about a specific TV show",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"tmdb_id": map[string]interface{}{
					"type":        "integer",
					"description": "The TMDB ID of the TV show",
				},
			},
			"required": []string{"tmdb_id"},
		},
	},
	{
		Name:        "get_recommendations",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Get recommendations based on a movie or TV show",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"tmdb_id": map[string]interface{}{
					"type":        "integer",
					"description": "The TMDB ID of the movie or TV show",
				},
				"media_type": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"movie", "tv"},
					"description": "Whether this is a movie or TV show",
				},
			},
			"required": []string{"tmdb_id", "media_type"},
		},
	},
	{
		Name:        "search_books",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Search the selected Chaptarr instance by title or author. Preserve each result's foreign_book_id, instance_id, title and search_term for status, requests, and display. Books and authors with similar names remain distinct.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"catalog": map[string]interface{}{"type": "string", "enum": []string{"library"}, "description": "Search Chaptarr directly. Open Library search has retired."},

				"instance_id": map[string]interface{}{"type": "string", "description": "Selected authorized Chaptarr or Lidarr instance."},

				"query": map[string]interface{}{
					"type":        "string",
					"description": "The book title or author to search for",
				},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "search_music",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Search albums, EPs, and singles in one MusicBrainz catalog, enriched with selected-library records and saved requests by release-group ID. Preserve foreign_id (also foreign_album_id), instance_id, title, and search_term for display and requests. Explicit public, library, and all modes retain the legacy catalog interfaces. Request one release, never a discography.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"catalog":     map[string]interface{}{"type": "string", "enum": []string{"unified", "all", "public", "library"}, "description": "Omit for unified album, EP, and single search. Explicit all, public, and library preserve legacy searches."},
				"page":        map[string]interface{}{"type": "integer", "minimum": 1, "description": "Public catalog page, starting at 1."},
				"instance_id": map[string]interface{}{"type": "string", "description": "Selected authorized Lidarr instance."},

				"query": map[string]interface{}{
					"type":        "string",
					"description": "The album or artist to search for",
				},
			},
			"required": []string{"query"},
		},
	},
	{
		Name:        "check_request_status",
		Permission:  auth.PermissionMediaRequest,
		Description: "Check if a movie, TV show, book, or album is available, requested, or downloading on the media server. Movies/TV are keyed by tmdb_id; books by the foreign_book_id from search_books (per-format ebook/audiobook state is included); music by the foreign_album_id from search_music.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"catalog_ref": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"provider": map[string]interface{}{"type": "string", "enum": []string{"musicbrainz", "musicbrainz_release"}}, "id": map[string]interface{}{"type": "string"}}, "required": []string{"provider", "id"}, "description": "Public identity from catalog search, separate from a native foreign_id."},

				"tmdb_id": map[string]interface{}{
					"type":        "integer",
					"description": "The TMDB ID of the movie or TV show (movie/tv only)",
				},
				"media_type": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"movie", "tv", "book", "music"},
					"description": "Whether this is a movie, TV show, book, or album",
				},
				"foreign_id": map[string]interface{}{
					"type":        "string",
					"description": "Book/music only: the foreign_book_id from search_books or foreign_album_id from search_music",
				},
				"instance_id": map[string]interface{}{
					"type":        "string",
					"description": "Optional library instance to read (movie/tv: an id from get_request_options' libraries; book/music: a Chaptarr or Lidarr instance id). Omit for the user's default library.",
				},
			},
			"required": []string{"media_type"},
		},
	},
	{
		Name:        "get_request_options",
		Permission:  auth.PermissionMediaRequest,
		Description: "Show request choices, quality profiles, libraries and current request allowances. Optional preview prices a selected request without reserving allowance. TV costs one unit per selected season; books have separate ebook and audiobook allowances. Use preview to offer an affordable selection; submission always recalculates.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"tmdb_id": map[string]interface{}{"type": "integer", "minimum": 1, "description": "New movie or series destination options for this TMDB title and selected library."},
				"preview": map[string]interface{}{"type": "object", "description": "Optional selected request to price without reservation. Uses this call's media_type and default instance_id.", "properties": map[string]interface{}{
					"destination_key":         map[string]interface{}{"type": "string"},
					"destination_revision":    map[string]interface{}{"type": "string"},
					"existing_title_revision": map[string]interface{}{"type": "string"},
					"tmdb_id":                 map[string]interface{}{"type": "integer"},
					"title":                   map[string]interface{}{"type": "string"},
					"foreign_id":              map[string]interface{}{"type": "string"},
					"book_format":             map[string]interface{}{"type": "string", "enum": []string{"ebook", "audiobook", "both"}},
					"season_scope":            map[string]interface{}{"type": "string", "enum": []string{"all", "first", "latest", "pilot"}},
					"seasons":                 map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "integer", "minimum": 1}},
					"instance_id":             map[string]interface{}{"type": "string"},
					"search_term":             map[string]interface{}{"type": "string"},
					"catalog_ref":             map[string]interface{}{"type": "object", "properties": map[string]interface{}{"provider": map[string]interface{}{"type": "string", "enum": []string{"musicbrainz", "musicbrainz_release"}}, "id": map[string]interface{}{"type": "string"}}, "required": []string{"provider", "id"}},
				}},
				"media_type": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"movie", "tv", "book", "music"},
					"description": "Whether the planned request is a movie, TV show, book, or album",
				},
				"instance_id": map[string]interface{}{
					"type":        "string",
					"description": "Optional library instance whose quality profiles to list (profiles belong to a library; a sibling's ids are meaningless). Omit for the user's default library.",
				},
			},
			"required": []string{"media_type"},
		},
	},
	{
		Name:        "request_media",
		Permission:  auth.PermissionMediaRequest,
		Description: "Request a movie, selected TV seasons, book formats, or album under the user's request allowance. Use get_request_options with preview to check cost; preserve the user's selection on request_quota_exceeded and ask them to reduce it. Movies/TV use tmdb_id; books use foreign_book_id from search_books; music uses foreign_album_id from search_music. Quality choices do not have separate allowances.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"search_term":  map[string]interface{}{"type": "string", "description": "Original Chaptarr search query that returned the selected book."},
				"request_mode": map[string]interface{}{"type": "string", "enum": []string{"missing", "library_copy"}, "description": "Movies/TV: missing (default) uses accessible media-server coverage and TV follows only selected seasons. library_copy deliberately requests a separate copy in the selected automation library; use only when the user explicitly requests that copy."},
				"season_scope": map[string]interface{}{"type": "string", "enum": []string{"all", "first", "latest", "pilot"}, "description": "TV selection when no explicit seasons are supplied. A pilot costs one season."},
				"seasons":      map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "integer", "minimum": 1}, "description": "Explicit TV seasons shown to the user, excluding specials. Overrides season_scope when season choice is allowed."},
				"catalog_ref":  map[string]interface{}{"type": "object", "properties": map[string]interface{}{"provider": map[string]interface{}{"type": "string", "enum": []string{"musicbrainz", "musicbrainz_release"}}, "id": map[string]interface{}{"type": "string"}}, "required": []string{"provider", "id"}, "description": "Public identity from catalog search, separate from a native foreign_id."},

				"request_id": map[string]interface{}{"type": "integer", "description": "Saved request to retry, cancel, or confirm."},
				"action":     map[string]interface{}{"type": "string", "enum": []string{"retry", "cancel", "stop_follow"}, "description": "Modify saved delivery. confirm uses foreign_id and is allowed only after the user explicitly chooses that book from the offered matches. Never infer confirmation from title similarity."},

				"tmdb_id": map[string]interface{}{
					"type":        "integer",
					"description": "The TMDB ID of the movie or TV show (movie/tv only)",
				},
				"media_type": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"movie", "tv", "book", "music"},
					"description": "Whether this is a movie, TV show, book, or album",
				},
				"foreign_id": map[string]interface{}{
					"type":        "string",
					"description": "Book/music only: the foreign_book_id from search_books or foreign_album_id from search_music (required for book and music)",
				},
				"book_format": map[string]interface{}{
					"type":        "string",
					"enum":        []string{"ebook", "audiobook", "both"},
					"description": "Book only: which format to request. Omitting it defaults to \"both\", which requests the ebook AND the audiobook as two separate records — ask the user which format they want when the conversation doesn't make it clear.",
				},
				"title": map[string]interface{}{
					"type":        "string",
					"description": "Book/music only: the exact title from search_books or search_music (used when the record must be added to the library)",
				},
				"quality_profile_id": map[string]interface{}{
					"type":        "integer",
					"minimum":     1,
					"description": "Optional Radarr/Sonarr quality profile ID (movie/tv only). Honored only when the requester is allowed to choose quality; otherwise their configured default is used.",
				},
				"destination_key":         map[string]interface{}{"type": "string", "description": "New movie or series only. Use the key the user chose from get_request_options for this title and instance. Omit for the permitted default."},
				"destination_revision":    map[string]interface{}{"type": "string", "description": "The revision from get_request_options. Required with a destination key; use the same instance_id."},
				"existing_title_revision": map[string]interface{}{"type": "string", "description": "If get_request_options returns this value, use it with the same instance_id instead of destination fields to require that the existing title is still present."},
				"instance_id": map[string]interface{}{
					"type":        "string",
					"description": "Optional library instance to request on, from get_request_options' libraries — e.g. an HD vs 4K split. Only libraries granted to the user are accepted. Omit for their default library.",
				},
			},
			"required": []string{"media_type"},
		},
	},
	{
		Name:        "list_my_requests",
		Permission:  auth.PermissionMediaRequest,
		Description: "List the current user's media request history",
		InputSchema: map[string]interface{}{
			"type":       "object",
			"properties": map[string]interface{}{},
		},
	},
	{
		Name:        "display_media",
		Permission:  auth.PermissionMediaDiscover,
		Description: "Display specific movies, TV shows, books, or albums in the UI carousel. Call this whenever your answer names concrete titles to showcase, including recommendations, search/trending picks, franchise/title-list answers, or count answers that enumerate titles. Keep the item order identical to the order you mention in text. Call it before or while writing your prose so the results appear early, never repeat an already-written list afterwards, and never mention the carousel or its position in your reply. Prefer TMDB IDs (movies/TV), foreign_book_ids (books), or foreign_album_ids (music) copied from prior tool results; if you only have exact title/year values for a movie/show, omit tmdb_id and the server will resolve and verify them.",
		InputSchema: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"items": map[string]interface{}{
					"type":        "array",
					"description": "List of media items to display, ordered by relevance (max 10)",
					"maxItems":    10,
					"items": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"tmdb_id": map[string]interface{}{
								"type":        "integer",
								"description": "The TMDB ID of the movie or TV show when known from prior tool output. Omit or pass 0 to resolve by exact title/year.",
							},
							"media_type": map[string]interface{}{
								"type":        "string",
								"enum":        []string{"movie", "tv", "book", "music"},
								"description": "Whether this is a movie, TV show, book, or album",
							},
							"catalog_ref": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"provider": map[string]interface{}{"type": "string", "enum": []string{"musicbrainz"}}, "id": map[string]interface{}{"type": "string"}}, "required": []string{"provider", "id"}, "description": "Public source identity from search; use instead of a native foreign_id."},
							"instance_id": map[string]interface{}{"type": "string", "description": "Selected library instance from the search."},
							"foreign_id": map[string]interface{}{
								"type":        "string",
								"description": "Book/music only: the foreign_book_id from search_books or foreign_album_id from search_music (required for book and music items)",
							},
							"title": map[string]interface{}{
								"type":        "string",
								"description": "Exact title from the prior search/tool result for this item",
							},
							"year": map[string]interface{}{
								"type":        "string",
								"description": "Four-digit release/first-air year from the prior search/tool result, if available",
							},
						},
						"required": []string{"media_type", "title"},
					},
				},
			},
			"required": []string{"items"},
		},
	},
}

// MediaResultItem is the structured data the MCP App UI renders.
type MediaResultItem struct {
	CatalogRef  *request.CatalogRef `json:"catalog_ref,omitempty"`
	InstanceID  string              `json:"instance_id,omitempty"`
	ID          int                 `json:"id"`
	Title       string              `json:"title"`
	Year        string              `json:"year,omitempty"`
	PosterPath  string              `json:"poster_path,omitempty"`
	VoteAverage float64             `json:"vote_average,omitempty"`
	Overview    string              `json:"overview,omitempty"`
	MediaType   string              `json:"media_type,omitempty"`
	// Book identity/artwork. Books have no TMDB id (ID stays 0): ForeignID is
	// the Chaptarr foreignBookId the detail route keys on, and PosterURL is an
	// absolute external metadata-CDN cover (never an arr-origin URL).
	ForeignID string `json:"foreign_id,omitempty"`
	PosterURL string `json:"poster_url,omitempty"`
}

// ToolResult holds the plain-text output (for LLM consumption) and optional
// structured data (for the MCP App UI).
type ToolResult struct {
	// PendingApproval is a display-only identifier, never execution authority.
	PendingApproval int64
	Text            string
	StructuredData  any // nil for tools without UI; []MediaResultItem for search/browse tools
	// ReleaseCandidates is internal, server-observed metadata used to bind a
	// remediation proposal to the exact candidate the model just saw. Reference
	// is a strict one-way SHA-256 selector; raw release capabilities never cross
	// this boundary.
	ReleaseCandidates []ReleaseCandidate
	// Verification is server-authored, typed evidence for safety-sensitive
	// callers. It is never inferred from the model-facing Text field.
	Verification *ToolVerification
}

type ReleaseCandidate struct {
	Reference  string
	IndexerID  int
	Title      string
	Quality    string
	Size       int64
	Protocol   string
	Indexer    string
	Rejected   bool
	Rejections []string
}

// ToolVerification describes one exact, scoped observation made by a read
// tool. Remediation uses it to distinguish "the model read something" from
// deterministic proof that the detector's original queue target disappeared.
type ToolVerification struct {
	Kind          string
	ExactScope    bool
	TargetPresent bool
}

const VerificationQueueTarget = "queue_target"

// VerificationSeasonClean is the typed witness for a season that was filled
// before it aired: TargetPresent reports whether the impossible content is STILL
// there. A queue-shaped incident proves recovery by its queue row disappearing;
// this one has no queue row and never did, so its recovery is the season no
// longer holding files for episodes that have not aired.
const VerificationSeasonClean = "season_clean"

// ToolsWithUI is the set of externally exposed MCP tools backed by the bundled
// MCP App resource. Do not add in-app-only receipt payloads here: mcpserver
// uses this map to attach the media-results resource URI to tool metadata.
var ToolsWithUI = map[string]bool{
	"display_media": true,
}

// ToolsWithStructuredResults is the set of tool results forwarded to
// Cantinarr's native chat client for rich rendering. It is intentionally wider
// than ToolsWithUI because configuration receipts are native Flutter UI, not
// the external media-results MCP App.
var ToolsWithStructuredResults = map[string]bool{
	"display_media":        true,
	"apply_profile_change": true,
	"upsert_custom_format": true,
}

type PendingApproval struct {
	ID int64 `json:"id"`
}

// ClientData is for Cantinarr's stream, not model transcripts or MCP Apps.
func (r *ToolResult) ClientData(tool string) any {
	if r.PendingApproval > 0 {
		return PendingApproval{ID: r.PendingApproval}
	}
	if ToolsWithStructuredResults[tool] {
		return r.StructuredData
	}
	return nil
}

func toMediaResultItems(results []tmdb.SearchResult, limit int) []MediaResultItem {
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	items := make([]MediaResultItem, 0, len(results))
	for _, r := range results {
		title := r.Title
		if title == "" {
			title = r.Name
		}
		date := r.ReleaseDate
		if date == "" {
			date = r.FirstAirDate
		}
		year := ""
		if len(date) >= 4 {
			year = date[:4]
		}
		items = append(items, MediaResultItem{
			ID:          r.ID,
			Title:       title,
			Year:        year,
			PosterPath:  r.PosterPath,
			VoteAverage: r.VoteAverage,
			Overview:    r.Overview,
			MediaType:   r.MediaType,
		})
	}
	return items
}

func formatSearchResults(results []tmdb.SearchResult, limit int) string {
	if len(results) == 0 {
		return "No results found."
	}
	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	var sb strings.Builder
	for i, r := range results {
		title := r.Title
		if title == "" {
			title = r.Name
		}
		date := r.ReleaseDate
		if date == "" {
			date = r.FirstAirDate
		}
		year := ""
		if len(date) >= 4 {
			year = date[:4]
		}
		fmt.Fprintf(&sb, "%d. %s", i+1, title)
		if year != "" {
			fmt.Fprintf(&sb, " (%s)", year)
		}
		fmt.Fprintf(&sb, " [TMDB ID: %d]", r.ID)
		if r.MediaType != "" {
			fmt.Fprintf(&sb, " [media_type: %s]", r.MediaType)
		}
		if r.VoteAverage > 0 {
			fmt.Fprintf(&sb, " - Rating: %.1f/10", r.VoteAverage)
		}
		sb.WriteString("\n")
		if r.Overview != "" {
			overview := r.Overview
			if len(overview) > 200 {
				overview = overview[:200] + "..."
			}
			fmt.Fprintf(&sb, "   %s\n", overview)
		}
	}
	return sb.String()
}

func (s *ToolServer) searchMovies(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	results, err := tmdbClient.SearchMovies(params.Query)
	if err != nil {
		return nil, err
	}
	results, hidden, err := s.filterResults(ctx, policy, results, contentpolicy.MediaMovie)
	if err != nil {
		return nil, err
	}
	return &ToolResult{
		Text:           formatSearchResults(results, 10) + hiddenNote(hidden),
		StructuredData: toMediaResultItems(results, 10),
	}, nil
}

const maxMovieCollectionResults = 3

func (s *ToolServer) searchMovieCollections(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	matches, err := tmdbClient.SearchMovieCollections(params.Query)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return &ToolResult{Text: "No movie collections found."}, nil
	}
	if len(matches) > maxMovieCollectionResults {
		matches = matches[:maxMovieCollectionResults]
	}

	collections := make([]tmdb.MovieCollection, 0, len(matches))
	var failures []string
	for _, match := range matches {
		collection, err := tmdbClient.GetMovieCollection(match.ID)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s [%d]: %s", match.Name, match.ID, err.Error()))
			continue
		}
		collections = append(collections, *collection)
	}
	if len(collections) == 0 {
		return &ToolResult{Text: fmt.Sprintf("Movie collections were found, but details could not be loaded: %s", strings.Join(failures, "; "))}, nil
	}

	// A kids account sees each collection cut to the parts it may see; a
	// collection with nothing left is dropped whole.
	hidden := 0
	if policy != nil {
		kept := make([]tmdb.MovieCollection, 0, len(collections))
		for _, collection := range collections {
			parts, partsHidden, err := s.filterResults(ctx, policy, collection.Parts, contentpolicy.MediaMovie)
			if err != nil {
				return nil, err
			}
			hidden += partsHidden
			if len(parts) == 0 {
				continue
			}
			collection.Parts = parts
			kept = append(kept, collection)
		}
		collections = kept
		if len(collections) == 0 {
			return &ToolResult{Text: "No movie collections are available for this account." + hiddenNote(hidden)}, nil
		}
	}

	text := formatMovieCollectionResults(collections, maxDisplayMediaItems)
	if len(failures) > 0 {
		text += fmt.Sprintf("\nSome collection details could not be loaded: %s\n", strings.Join(failures, "; "))
	}
	return &ToolResult{Text: text + hiddenNote(hidden)}, nil
}

func formatMovieCollectionResults(collections []tmdb.MovieCollection, maxParts int) string {
	if len(collections) == 0 {
		return "No movie collections found."
	}
	var sb strings.Builder
	for i, collection := range collections {
		parts := collection.Parts
		displayedParts := parts
		if maxParts > 0 && len(displayedParts) > maxParts {
			displayedParts = displayedParts[:maxParts]
		}
		fmt.Fprintf(&sb, "%d. %s [collection ID: %d] - %d movie(s)\n", i+1, collection.Name, collection.ID, len(parts))
		for _, part := range displayedParts {
			title := part.Title
			if title == "" {
				title = part.Name
			}
			year := searchResultYear(part)
			fmt.Fprintf(&sb, "   - %s", title)
			if year != "" {
				fmt.Fprintf(&sb, " (%s)", year)
			}
			fmt.Fprintf(&sb, " [TMDB ID: %d] [media_type: movie]\n", part.ID)
		}
		if maxParts > 0 && len(parts) > maxParts {
			fmt.Fprintf(&sb, "   ...and %d more movie(s).\n", len(parts)-maxParts)
		}
	}
	return sb.String()
}

func (s *ToolServer) searchTVShows(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	results, err := tmdbClient.SearchTV(params.Query)
	if err != nil {
		return nil, err
	}
	results, hidden, err := s.filterResults(ctx, policy, results, contentpolicy.MediaTV)
	if err != nil {
		return nil, err
	}
	return &ToolResult{
		Text:           formatSearchResults(results, 10) + hiddenNote(hidden),
		StructuredData: toMediaResultItems(results, 10),
	}, nil
}

func (s *ToolServer) getTrending(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		MediaType  string `json:"media_type"`
		TimeWindow string `json:"time_window"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	results, err := tmdbClient.GetTrending(params.MediaType, params.TimeWindow)
	if err != nil {
		return nil, err
	}
	// Trending entries name their own media type; the parameter covers a
	// single-type ask whose entries do not.
	results, hidden, err := s.filterResults(ctx, policy, results, strings.ToLower(strings.TrimSpace(params.MediaType)))
	if err != nil {
		return nil, err
	}
	return &ToolResult{
		Text:           formatSearchResults(results, 10) + hiddenNote(hidden),
		StructuredData: toMediaResultItems(results, 10),
	}, nil
}

func (s *ToolServer) getMovieDetails(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		TmdbID int `json:"tmdb_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	movie, err := tmdbClient.GetMovieDetails(params.TmdbID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.allowsTitle(ctx, policy, contentpolicy.Candidate{MediaType: contentpolicy.MediaMovie, TMDBID: movie.ID, Adult: movie.Adult, GenreIDs: movie.GenreIDs()})
	if err != nil {
		return nil, err
	}
	if !allowed {
		return &ToolResult{Text: titleNotAvailableText}, nil
	}
	data, _ := json.Marshal(movie)
	return &ToolResult{Text: string(data)}, nil
}

func (s *ToolServer) getTVDetails(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		TmdbID int `json:"tmdb_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	tv, err := tmdbClient.GetTVDetails(params.TmdbID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.allowsTitle(ctx, policy, contentpolicy.Candidate{MediaType: contentpolicy.MediaTV, TMDBID: tv.ID, Adult: tv.Adult, GenreIDs: tv.GenreIDs()})
	if err != nil {
		return nil, err
	}
	if !allowed {
		return &ToolResult{Text: titleNotAvailableText}, nil
	}
	data, _ := json.Marshal(tv)
	return &ToolResult{Text: string(data)}, nil
}

func (s *ToolServer) getRecommendations(ctx context.Context, input json.RawMessage, policy *contentpolicy.Policy) (*ToolResult, error) {
	tmdbClient := s.creds.TMDB()
	if tmdbClient == nil {
		return &ToolResult{Text: "TMDB is not configured on the server."}, nil
	}
	var params struct {
		TmdbID    int    `json:"tmdb_id"`
		MediaType string `json:"media_type"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	results, err := tmdbClient.GetRecommendations(params.TmdbID, params.MediaType)
	if err != nil {
		return nil, err
	}
	results, hidden, err := s.filterResults(ctx, policy, results, strings.ToLower(strings.TrimSpace(params.MediaType)))
	if err != nil {
		return nil, err
	}
	return &ToolResult{
		Text:           formatSearchResults(results, 10) + hiddenNote(hidden),
		StructuredData: toMediaResultItems(results, 10),
	}, nil
}

// searchBooks looks a query up on the user's effective Chaptarr instance.
// Books have no TMDB identity: every hit surfaces the foreign_book_id the
// other book flows key on, plus a carousel item with its external cover.
func (s *ToolServer) searchBooks(input json.RawMessage, userID int64) (*ToolResult, error) {
	var params struct {
		Query      string `json:"query"`
		Catalog    string `json:"catalog"`
		Page       int    `json:"page"`
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if params.Catalog == "public" {
		return retiredBookCatalogResult(), nil
	}
	results, err := s.request.SearchBooksForUserInInstance(userID, params.Query, params.InstanceID)
	if errors.Is(err, request.ErrNoChaptarrAccess) {
		return &ToolResult{Text: "Books are not available for this account (no book server is configured or granted)."}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return &ToolResult{Text: fmt.Sprintf("No books found for %q in the selected Chaptarr catalog. This does not rule out another query or another library.", params.Query)}, nil
	}
	const maxBookResults = 10
	if len(results) > maxBookResults {
		results = results[:maxBookResults]
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Found %d book(s) for %q:", len(results), params.Query)
	items := make([]MediaResultItem, 0, len(results))
	for _, r := range results {
		fmt.Fprintf(&sb, "\n- %s", r.Title)
		if r.AuthorName != "" {
			fmt.Fprintf(&sb, " by %s", r.AuthorName)
		}
		if r.Year > 0 {
			fmt.Fprintf(&sb, " (%d)", r.Year)
		}
		fmt.Fprintf(&sb, " [foreign_book_id: %s, instance_id: %s, search_term: %q]", r.ForeignBookID, r.InstanceID, params.Query)
		year := ""
		if r.Year > 0 {
			year = strconv.Itoa(r.Year)
		}
		items = append(items, MediaResultItem{
			Title: r.Title, Year: year, Overview: r.Overview,
			MediaType: "book", ForeignID: r.ForeignBookID, PosterURL: r.RemoteCover, InstanceID: r.InstanceID,
		})
	}
	sb.WriteString("\nUse the foreign_book_id with check_request_status, request_media, and display_media.")
	return &ToolResult{Text: sb.String(), StructuredData: items}, nil
}

func (s *ToolServer) searchMusic(input json.RawMessage, userID int64, contexts ...context.Context) (*ToolResult, error) {
	var params struct {
		Query      string `json:"query"`
		Catalog    string `json:"catalog"`
		Page       int    `json:"page"`
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if params.Catalog == "public" || params.Catalog == "all" {
		return s.searchCatalogs(input, userID, "music")
	}
	if params.Catalog == "" || params.Catalog == "unified" {
		ctx := context.Background()
		if len(contexts) > 0 {
			ctx = contexts[0]
		}
		if params.Page == 0 {
			params.Page = 1
		}
		out, err := s.request.UnifiedMusicSearch(ctx, userID, params.Query, params.InstanceID, params.Page)
		if err != nil {
			return nil, err
		}
		body, _ := json.Marshal(out)
		items := make([]MediaResultItem, 0, len(out.Results))
		for _, r := range out.Results {
			items = append(items, MediaResultItem{Title: r.Title, MediaType: "music", ForeignID: r.ForeignID, InstanceID: r.InstanceID, PosterURL: r.Artwork})
		}
		return &ToolResult{Text: string(body), StructuredData: items}, nil
	}
	if params.Catalog != "library" {
		return nil, fmt.Errorf("invalid music catalog")
	}
	results, err := s.request.SearchAlbumsForUserInInstance(userID, params.Query, params.InstanceID)
	if errors.Is(err, request.ErrNoLidarrAccess) {
		return &ToolResult{Text: "Music is not available for this account (no music server is configured or granted)."}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return &ToolResult{Text: fmt.Sprintf("No music found for %q.", params.Query)}, nil
	}
	const maxMusicResults = 10
	if len(results) > maxMusicResults {
		results = results[:maxMusicResults]
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Found %d album(s) for %q:", len(results), params.Query)
	items := make([]MediaResultItem, 0, len(results))
	for _, r := range results {
		fmt.Fprintf(&sb, "\n- %s", r.Title)
		if r.ArtistName != "" {
			fmt.Fprintf(&sb, " by %s", r.ArtistName)
		}
		if r.Year > 0 {
			fmt.Fprintf(&sb, " (%d)", r.Year)
		}
		fmt.Fprintf(&sb, " [foreign_album_id: %s]", r.ForeignAlbumID)
		year := ""
		if r.Year > 0 {
			year = strconv.Itoa(r.Year)
		}
		items = append(items, MediaResultItem{
			Title: r.Title, Year: year, Overview: r.Overview,
			MediaType: "music", ForeignID: r.ForeignAlbumID, PosterURL: r.RemoteCover,
		})
	}
	sb.WriteString("\nUse the foreign_album_id with check_request_status, request_media, and display_media.")
	return &ToolResult{Text: sb.String(), StructuredData: items}, nil
}

func (s *ToolServer) checkRequestStatus(input json.RawMessage, userID int64) (*ToolResult, error) {
	var params struct {
		CatalogRef *request.CatalogRef `json:"catalog_ref"`
		RequestID  int64               `json:"request_id"`
		Action     string              `json:"action"`
		TmdbID     int                 `json:"tmdb_id"`
		MediaType  string              `json:"media_type"`
		ForeignID  string              `json:"foreign_id"`
		InstanceID string              `json:"instance_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if params.RequestID > 0 {
		status, err := s.request.DeliveryByID(userID, params.RequestID, false)
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(status)
		return &ToolResult{Text: string(data)}, nil
	}
	if params.CatalogRef != nil {
		status, err := s.request.DeliveryStatus(userID, params.MediaType, params.ForeignID, params.InstanceID, params.CatalogRef)
		if err != nil {
			return nil, err
		}

		data, _ := json.Marshal(status)
		return &ToolResult{Text: string(data)}, nil
	}
	if params.MediaType == "book" {
		if strings.TrimSpace(params.ForeignID) == "" {
			return &ToolResult{Text: "A book status check requires the foreign_id from search_books."}, nil
		}
		status, err := s.request.GetUserBookStatusForInstance(userID, params.ForeignID, params.InstanceID)
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(status)
		return &ToolResult{Text: string(data)}, nil
	}
	if params.MediaType == "music" {
		if strings.TrimSpace(params.ForeignID) == "" {
			return &ToolResult{Text: "A music status check requires the foreign_id from search_music."}, nil
		}
		status, err := s.request.GetUserMusicStatusForInstance(userID, params.ForeignID, params.InstanceID)
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(status)
		return &ToolResult{Text: string(data)}, nil
	}
	if params.TmdbID <= 0 {
		return &ToolResult{Text: "A movie/TV status check requires the tmdb_id from search results."}, nil
	}
	// The selection is authorized by the request service; when the user holds
	// more than one library the response's instance_statuses map carries each
	// library's own state.
	status, err := s.request.GetUserStatus(userID, params.TmdbID, params.MediaType, params.InstanceID)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(status)
	return &ToolResult{Text: string(data)}, nil
}

func (s *ToolServer) getRequestOptions(input json.RawMessage, userID int64, role string) (*ToolResult, error) {
	var params struct {
		MediaType  string          `json:"media_type"`
		InstanceID string          `json:"instance_id"`
		TmdbID     int             `json:"tmdb_id"`
		Preview    json.RawMessage `json:"preview"`
	}
	if err := request.DecodeDestinationBody(bytes.NewReader(input), &params, false, false); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if params.MediaType != "movie" && params.MediaType != "tv" && params.MediaType != "book" && params.MediaType != "music" {
		return &ToolResult{Text: "Request options require media_type movie, tv, book, or music."}, nil
	}
	opts, err := s.request.GetRequestOptions(userID, auth.HasPermission(role, auth.PermissionAdmin), params.MediaType, params.InstanceID, params.TmdbID)
	if err != nil {
		return nil, err
	}
	var preview *requestquota.Preview
	if params.Preview != nil && !bytes.Equal(params.Preview, []byte("null")) {
		var selection request.CreateRequest
		if err := request.DecodeMediaRequestBody(bytes.NewReader(params.Preview), &selection); err != nil {
			return nil, fmt.Errorf("parse preview: %w", err)
		}
		selection.MediaType = params.MediaType
		if selection.InstanceID == "" {
			selection.InstanceID = params.InstanceID
		}
		preview, err = s.request.PreviewRequest(userID, &selection)
		if err != nil {
			return nil, err
		}
	}
	// When the caller holds more than one library for the media type, list
	// them (id, name, is_default — names only, never hosts) so the model can
	// route request_media's instance_id. Single-library users get exactly the
	// old payload.
	data, _ := json.Marshal(struct {
		*request.RequestOptions
		Libraries []toolLibrary         `json:"libraries,omitempty"`
		Preview   *requestquota.Preview `json:"preview,omitempty"`
	}{opts, s.visibleLibraries(userID, params.MediaType), preview})
	return &ToolResult{Text: string(data)}, nil
}

// toolLibrary is one library a requester may aim a request at, as listed in
// get_request_options' response.
type toolLibrary struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	IsDefault bool   `json:"is_default"`
}

// visibleLibraries returns the caller's visible libraries for a media type
// when they hold more than one, or nil (single-library callers keep the
// pre-libraries payload byte for byte).
func (s *ToolServer) visibleLibraries(userID int64, mediaType string) []toolLibrary {
	if s.registry == nil {
		return nil
	}
	serviceType := ""
	switch mediaType {
	case "movie":
		serviceType = "radarr"
	case "tv":
		serviceType = "sonarr"
	case "book":
		serviceType = "chaptarr"
	case "music":
		serviceType = "lidarr"
	default:
		return nil
	}
	visible, err := s.registry.VisibleInstanceIDs(userID, serviceType)
	if err != nil || len(visible) < 2 {
		return nil
	}
	summaries, err := s.registry.ListInstanceSummaries(serviceType)
	if err != nil {
		return nil
	}
	defaultID, err := s.registry.EffectiveDefaultInstanceID(userID, serviceType)
	if err != nil {
		return nil
	}
	names := make(map[string]string, len(summaries))
	for _, summary := range summaries {
		names[summary.ID] = summary.Name
	}
	libraries := make([]toolLibrary, 0, len(visible))
	for _, id := range visible {
		name, ok := names[id]
		if !ok {
			continue
		}
		libraries = append(libraries, toolLibrary{ID: id, Name: name, IsDefault: id == defaultID})
	}
	if len(libraries) < 2 {
		return nil
	}
	return libraries
}

func (s *ToolServer) requestMedia(input json.RawMessage, userID int64) (*ToolResult, error) {
	var params struct {
		RequestMode           string              `json:"request_mode"`
		SeasonScope           string              `json:"season_scope"`
		Seasons               []int               `json:"seasons"`
		CatalogRef            *request.CatalogRef `json:"catalog_ref"`
		RequestID             int64               `json:"request_id"`
		Action                string              `json:"action"`
		TmdbID                int                 `json:"tmdb_id"`
		MediaType             string              `json:"media_type"`
		ForeignID             string              `json:"foreign_id"`
		BookFormat            string              `json:"book_format"`
		Title                 string              `json:"title"`
		SearchTerm            string              `json:"search_term"`
		QualityProfileID      int                 `json:"quality_profile_id"`
		InstanceID            string              `json:"instance_id"`
		DestinationKey        string              `json:"destination_key"`
		DestinationRevision   string              `json:"destination_revision"`
		ExistingTitleRevision string              `json:"existing_title_revision"`
	}
	if err := request.DecodeMediaRequestBody(bytes.NewReader(input), &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if params.Action != "" && (params.DestinationKey != "" || params.DestinationRevision != "" || params.ExistingTitleRevision != "") {
		return nil, errors.New("a saved delivery action cannot change its destination")
	}
	if params.Action == "confirm" || (params.Action == "" && params.MediaType == "book" && params.CatalogRef != nil) {
		return retiredBookCatalogResult(), nil
	}
	if params.Action == "stop_follow" {
		response, err := s.request.StopTVFollow(userID, params.RequestID)
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(response)
		return &ToolResult{Text: string(data)}, nil
	}
	if params.Action != "" {
		response, err := s.request.DeliveryAction(context.Background(), userID, params.RequestID, params.Action, params.ForeignID, params.BookFormat)
		if errors.Is(err, bookdiscovery.ErrRetired) {
			return retiredBookCatalogResult(), nil
		}
		if err != nil {
			return nil, err
		}
		data, _ := json.Marshal(response)
		return &ToolResult{Text: string(data)}, nil
	}
	if params.MediaType == "book" && strings.TrimSpace(params.ForeignID) == "" && params.CatalogRef == nil {
		return &ToolResult{Text: "A book request requires the foreign_id from search_books."}, nil
	}
	if params.MediaType == "music" && strings.TrimSpace(params.ForeignID) == "" && params.CatalogRef == nil {
		return &ToolResult{Text: "A music request requires the foreign_id from search_music."}, nil
	}
	if params.MediaType != "book" && params.MediaType != "music" && params.TmdbID <= 0 {
		return &ToolResult{Text: "A movie/TV request requires the tmdb_id from search results."}, nil
	}
	// The request service authorizes the selection; a library outside the
	// user's granted set comes back as the benign "Request failed" text.
	resp, err := s.request.CreateMediaRequest(userID, &request.CreateRequest{
		RequestMode:           params.RequestMode,
		SeasonScope:           params.SeasonScope,
		Seasons:               params.Seasons,
		CatalogRef:            params.CatalogRef,
		TmdbID:                params.TmdbID,
		MediaType:             params.MediaType,
		ForeignID:             params.ForeignID,
		BookFormat:            params.BookFormat,
		Title:                 params.Title,
		SearchTerm:            params.SearchTerm,
		QualityProfileID:      params.QualityProfileID,
		InstanceID:            params.InstanceID,
		DestinationKey:        params.DestinationKey,
		DestinationRevision:   params.DestinationRevision,
		ExistingTitleRevision: params.ExistingTitleRevision,
	})
	if err != nil {
		var exceeded *requestquota.Exceeded
		if errors.As(err, &exceeded) {
			data, _ := json.Marshal(exceeded)
			return &ToolResult{Text: string(data)}, nil
		}
		return &ToolResult{Text: fmt.Sprintf("Request failed: %s", err.Error())}, nil
	}
	data, _ := json.Marshal(resp)
	return &ToolResult{Text: string(data)}, nil
}

const maxDisplayMediaItems = 10

func (s *ToolServer) displayMedia(ctx context.Context, input json.RawMessage, userID int64, policy *contentpolicy.Policy) (*ToolResult, error) {
	// Book items verify against the user's Chaptarr lookup, so a missing TMDB
	// credential only fails the movie/TV items rather than the whole call.
	var tmdbClient *tmdb.Client
	if s.creds != nil {
		tmdbClient = s.creds.TMDB()
	}
	var params struct {
		Items []struct {
			CatalogRef *request.CatalogRef `json:"catalog_ref"`
			InstanceID string              `json:"instance_id"`
			TmdbID     int                 `json:"tmdb_id"`
			MediaType  string              `json:"media_type"`
			ForeignID  string              `json:"foreign_id"`
			Title      string              `json:"title"`
			Year       string              `json:"year"`
		} `json:"items"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, fmt.Errorf("parse input: %w", err)
	}
	if len(params.Items) > maxDisplayMediaItems {
		params.Items = params.Items[:maxDisplayMediaItems]
	}

	// Book verification matches foreign ids against the user's OWN lookups —
	// first the cache their recent search_books call populated (no network),
	// then at most one live lookup per distinct title — so a model-invented id
	// or title can never reach the carousel. Lookup outcomes are memoized per
	// title so ten items cost at most a few Chaptarr round-trips, not ten.
	type bookLookup struct {
		results []request.BookSearchResult
		err     error
	}
	bookLookups := map[string]bookLookup{}
	type musicLookup struct {
		results []request.MusicSearchResult
		err     error
	}
	musicLookups := map[string]musicLookup{}
	bookResultsFor := func(title, instanceID string) bookLookup {
		key := instanceID + ":" + strings.ToLower(strings.TrimSpace(title))
		if cached, ok := bookLookups[key]; ok {
			return cached
		}
		results, err := s.request.SearchBooksForUserInInstance(userID, title, instanceID)
		looked := bookLookup{results: results, err: err}
		bookLookups[key] = looked
		return looked
	}

	musicResultsFor := func(title, instanceID string) musicLookup {
		key := instanceID + ":" + strings.ToLower(strings.TrimSpace(title))
		if cached, ok := musicLookups[key]; ok {
			return cached
		}
		results, err := s.request.SearchAlbumsForUserInInstance(userID, title, instanceID)
		looked := musicLookup{results: results, err: err}
		musicLookups[key] = looked
		return looked
	}

	items := make([]MediaResultItem, 0, len(params.Items))
	var failures []string
	for _, p := range params.Items {
		if strings.TrimSpace(p.Title) == "" {
			failures = append(failures, fmt.Sprintf("%s %d: missing title; pass the exact title for every displayed item", p.MediaType, p.TmdbID))
			continue
		}
		if (p.MediaType == "movie" || p.MediaType == "tv") && tmdbClient == nil {
			failures = append(failures, fmt.Sprintf("%s %q: TMDB is not configured on the server", p.MediaType, p.Title))
			continue
		}
		if p.CatalogRef != nil {
			if p.MediaType == "book" {
				return retiredBookCatalogResult(), nil
			}
			body, err := s.request.CatalogMetadata(ctx, userID, p.MediaType, p.InstanceID, p.CatalogRef)
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s %q: could not read this catalog record", p.MediaType, p.Title))
				continue
			}
			item := MediaResultItem{MediaType: p.MediaType, CatalogRef: p.CatalogRef, InstanceID: p.InstanceID}
			{
				var album musicdiscovery.Album
				if json.Unmarshal(body, &album) != nil {
					failures = append(failures, "Invalid album metadata")
					continue
				}
				item.Title, item.ForeignID, item.Overview = album.Title, album.ForeignID, album.Artist
				if len(album.ReleaseDate) >= 4 {
					item.Year = album.ReleaseDate[:4]
				}
			}
			items = append(items, item)
			continue
		}
		switch p.MediaType {
		case "book":
			foreignID := strings.TrimSpace(p.ForeignID)
			if foreignID == "" {
				failures = append(failures, fmt.Sprintf("book %q: missing foreign_id; copy it from search_books", p.Title))
				continue
			}
			match, cached := s.request.CachedBookByForeignIDInInstance(userID, foreignID, p.InstanceID)
			var lookupErr error
			if !cached {
				looked := bookResultsFor(p.Title, p.InstanceID)
				lookupErr = looked.err
				for i := range looked.results {
					if looked.results[i].ForeignBookID == foreignID {
						match = &looked.results[i]
						break
					}
				}
			}
			if match == nil {
				switch {
				case errors.Is(lookupErr, request.ErrNoChaptarrAccess):
					failures = append(failures, fmt.Sprintf("book %q: books are not available for this account", p.Title))
				case lookupErr != nil:
					// Host-free by construction: transport errors can embed the
					// instance URL and this text reaches the model/chat.
					failures = append(failures, fmt.Sprintf("book %q: the book lookup failed; retry without changing the foreign_id", p.Title))
				default:
					failures = append(failures, fmt.Sprintf("book %q: foreign_id %s did not match a lookup for that title; copy both from search_books", p.Title, foreignID))
				}
				continue
			}
			year := ""
			if match.Year > 0 {
				year = strconv.Itoa(match.Year)
			}
			items = append(items, MediaResultItem{
				Title: match.Title, Year: year, Overview: match.Overview,
				MediaType: "book", ForeignID: match.ForeignBookID, PosterURL: match.RemoteCover, InstanceID: p.InstanceID,
			})
		case "music":
			foreignID := strings.TrimSpace(p.ForeignID)
			if foreignID == "" {
				failures = append(failures, fmt.Sprintf("music %q: missing foreign_id; copy it from search_music", p.Title))
				continue
			}
			if body, err := s.request.CatalogMetadata(ctx, userID, "music", p.InstanceID, &request.CatalogRef{Provider: "musicbrainz", ID: foreignID}); err == nil {
				var album musicdiscovery.Album
				if json.Unmarshal(body, &album) == nil {
					items = append(items, MediaResultItem{Title: album.Title, Year: strings.Split(album.ReleaseDate, "-")[0], MediaType: "music", ForeignID: album.ForeignID, InstanceID: p.InstanceID, PosterURL: album.Artwork})
					continue
				}
			}
			match, cached := s.request.CachedAlbumByForeignIDInInstance(userID, foreignID, p.InstanceID)
			var lookupErr error
			if !cached {
				looked := musicResultsFor(p.Title, p.InstanceID)
				lookupErr = looked.err
				for i := range looked.results {
					if looked.results[i].ForeignAlbumID == foreignID {
						match = &looked.results[i]
						break
					}
				}
			}
			if match == nil {
				switch {
				case errors.Is(lookupErr, request.ErrNoLidarrAccess):
					failures = append(failures, fmt.Sprintf("music %q: music is not available for this account", p.Title))
				case lookupErr != nil:
					// Host-free by construction: transport errors can embed the
					// instance URL and this text reaches the model/chat.
					failures = append(failures, fmt.Sprintf("music %q: the album lookup failed; retry without changing the foreign_id", p.Title))
				default:
					failures = append(failures, fmt.Sprintf("music %q: foreign_id %s did not match a lookup for that title; copy both from search_music", p.Title, foreignID))
				}
				continue
			}
			year := ""
			if match.Year > 0 {
				year = strconv.Itoa(match.Year)
			}
			items = append(items, MediaResultItem{
				Title: match.Title, Year: year, Overview: match.Overview,
				MediaType: "music", ForeignID: match.ForeignAlbumID, PosterURL: match.RemoteCover, InstanceID: p.InstanceID,
			})
		case "movie":
			tmdbID := p.TmdbID
			if tmdbID <= 0 {
				result, err := resolveDisplayMediaSearchResult(
					tmdbClient.SearchMovies,
					p.Title,
					p.Year,
				)
				if err != nil {
					failures = append(failures, fmt.Sprintf("movie %q: %s", p.Title, err.Error()))
					continue
				}
				tmdbID = result.ID
			}
			movie, err := tmdbClient.GetMovieDetails(tmdbID)
			if err != nil {
				failures = append(failures, fmt.Sprintf("movie %d: %s", tmdbID, err.Error()))
				continue
			}
			year := ""
			if len(movie.ReleaseDate) >= 4 {
				year = movie.ReleaseDate[:4]
			}
			if reason := displayMediaMismatch(p.Title, p.Year, movie.Title, year); reason != "" {
				failures = append(failures, fmt.Sprintf("movie %d: %s", tmdbID, reason))
				continue
			}
			allowed, err := s.allowsTitle(ctx, policy, contentpolicy.Candidate{MediaType: contentpolicy.MediaMovie, TMDBID: movie.ID, Adult: movie.Adult, GenreIDs: movie.GenreIDs()})
			if err != nil {
				return nil, err
			}
			if !allowed {
				failures = append(failures, fmt.Sprintf("movie %d: not available for this account", tmdbID))
				continue
			}
			items = append(items, MediaResultItem{
				ID:          movie.ID,
				Title:       movie.Title,
				Year:        year,
				PosterPath:  movie.PosterPath,
				VoteAverage: movie.VoteAverage,
				Overview:    movie.Overview,
				MediaType:   "movie",
			})
		case "tv":
			tmdbID := p.TmdbID
			if tmdbID <= 0 {
				result, err := resolveDisplayMediaSearchResult(
					tmdbClient.SearchTV,
					p.Title,
					p.Year,
				)
				if err != nil {
					failures = append(failures, fmt.Sprintf("tv %q: %s", p.Title, err.Error()))
					continue
				}
				tmdbID = result.ID
			}
			tv, err := tmdbClient.GetTVDetails(tmdbID)
			if err != nil {
				failures = append(failures, fmt.Sprintf("tv %d: %s", tmdbID, err.Error()))
				continue
			}
			year := ""
			if len(tv.FirstAir) >= 4 {
				year = tv.FirstAir[:4]
			}
			if reason := displayMediaMismatch(p.Title, p.Year, tv.Name, year); reason != "" {
				failures = append(failures, fmt.Sprintf("tv %d: %s", tmdbID, reason))
				continue
			}
			allowed, err := s.allowsTitle(ctx, policy, contentpolicy.Candidate{MediaType: contentpolicy.MediaTV, TMDBID: tv.ID, Adult: tv.Adult, GenreIDs: tv.GenreIDs()})
			if err != nil {
				return nil, err
			}
			if !allowed {
				failures = append(failures, fmt.Sprintf("tv %d: not available for this account", tmdbID))
				continue
			}
			items = append(items, MediaResultItem{
				ID:          tv.ID,
				Title:       tv.Name,
				Year:        year,
				PosterPath:  tv.PosterPath,
				VoteAverage: tv.VoteAverage,
				Overview:    tv.Overview,
				MediaType:   "tv",
			})
		default:
			failures = append(failures, fmt.Sprintf("item %d: invalid media_type %q", p.TmdbID, p.MediaType))
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Displaying %d media item(s). The app renders them itself; never mention the carousel or where it appears in your reply.", len(items))
	if len(failures) > 0 {
		fmt.Fprintf(&sb, " Rejected or failed %d item(s): %s. If the user expects these items, call display_media again with exact titles, years, media types, and TMDB IDs from search/tool results when available.", len(failures), strings.Join(failures, "; "))
	}

	return &ToolResult{
		Text:           sb.String(),
		StructuredData: items,
	}, nil
}

type searchMediaFunc func(query string) ([]tmdb.SearchResult, error)

func resolveDisplayMediaSearchResult(search searchMediaFunc, title, year string) (tmdb.SearchResult, error) {
	results, err := search(title)
	if err != nil {
		return tmdb.SearchResult{}, err
	}
	if len(results) == 0 {
		return tmdb.SearchResult{}, fmt.Errorf("no TMDB results found")
	}

	wantTitle := normalizeMediaTitle(title)
	wantYear := strings.TrimSpace(year)
	var titleMatch *tmdb.SearchResult
	for i := range results {
		resultTitle := results[i].Title
		if resultTitle == "" {
			resultTitle = results[i].Name
		}
		if normalizeMediaTitle(resultTitle) != wantTitle {
			continue
		}
		if titleMatch == nil {
			titleMatch = &results[i]
		}
		resultYear := searchResultYear(results[i])
		if wantYear == "" || resultYear == "" || resultYear == wantYear {
			return results[i], nil
		}
	}

	if titleMatch != nil && wantYear == "" {
		return *titleMatch, nil
	}
	if wantYear != "" {
		return tmdb.SearchResult{}, fmt.Errorf("no exact title/year match found for %q (%s)", title, wantYear)
	}
	return tmdb.SearchResult{}, fmt.Errorf("no exact title match found for %q", title)
}

func searchResultYear(result tmdb.SearchResult) string {
	date := result.ReleaseDate
	if date == "" {
		date = result.FirstAirDate
	}
	if len(date) >= 4 {
		return date[:4]
	}
	return ""
}

func displayMediaMismatch(expectedTitle, expectedYear, actualTitle, actualYear string) string {
	if normalizeMediaTitle(expectedTitle) != normalizeMediaTitle(actualTitle) {
		return fmt.Sprintf("title mismatch: expected %q, got %q", expectedTitle, actualTitle)
	}
	expectedYear = strings.TrimSpace(expectedYear)
	if expectedYear != "" && actualYear != "" && expectedYear != actualYear {
		return fmt.Sprintf("year mismatch for %q: expected %s, got %s", actualTitle, expectedYear, actualYear)
	}
	return ""
}

func normalizeMediaTitle(title string) string {
	title = strings.ToLower(strings.TrimSpace(title))
	var sb strings.Builder
	lastSpace := false
	for _, r := range title {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			sb.WriteRune(r)
			lastSpace = false
			continue
		}
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if !lastSpace && sb.Len() > 0 {
				sb.WriteByte(' ')
				lastSpace = true
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func (s *ToolServer) listMyRequests(userID int64) (*ToolResult, error) {
	requests, err := s.request.GetRequests(userID)
	if err != nil {
		return nil, err
	}
	if len(requests) == 0 {
		return &ToolResult{Text: "No requests found."}, nil
	}
	var sb strings.Builder
	for i, r := range requests {
		fmt.Fprintf(&sb, "%d. %s (%s) - Status: %s - Requested: %s",
			i+1, r.Title, r.MediaType, r.Status, r.RequestedAt.Format("2006-01-02"))
		// "requested" is the closest single word for a book the server is still
		// retrying, and on its own it tells the assistant the library has the
		// title — so the assistant would reassure a requester about a record
		// that does not exist. Say what the status word cannot.
		if wait := r.BookFormatWait; wait != nil && len(r.Delivery) == 0 {
			detail := "the library is not ready for it yet"
			if wait.Reason == request.BookWaitReasonAuthorImport {
				detail = "the library is still importing its author"
			}
			fmt.Fprintf(&sb, " - Not in the library yet: %s. The library retries on its own and Cantinarr completes the request when it lands; nobody needs to approve anything.", detail)
		}
		for _, delivery := range r.Delivery {
			fmt.Fprintf(&sb, " - Saved request %d, %s delivery: %s", delivery.RequestID, delivery.Format, delivery.Message)
			if delivery.NextAttemptAt != nil {
				fmt.Fprintf(&sb, " Next attempt: %s.", delivery.NextAttemptAt.Format(time.RFC3339))
			}
		}
		sb.WriteByte('\n')
	}
	return &ToolResult{Text: sb.String()}, nil
}

// searchCatalogs returns independently labelled sections, retaining successful
// results when the other provider is unavailable. Source IDs never masquerade
// as native service IDs.
func (s *ToolServer) searchCatalogs(input json.RawMessage, userID int64, mediaType string) (*ToolResult, error) {
	var params struct {
		Query      string `json:"query"`
		Catalog    string `json:"catalog"`
		Page       int    `json:"page"`
		InstanceID string `json:"instance_id"`
	}
	if err := json.Unmarshal(input, &params); err != nil {
		return nil, err
	}
	if params.Page == 0 {
		params.Page = 1
	}
	type section struct {
		Source  string `json:"source"`
		Results any    `json:"results,omitempty"`
		Error   string `json:"error,omitempty"`
		Scope   string `json:"scope"`
	}
	sections := []section{}
	public := make(chan section, 1)
	go func() {
		body, err := s.request.SearchCatalog(userID, mediaType, params.Query, params.InstanceID, params.Page)
		part := section{Source: "public", Scope: "Public metadata search; does not establish library availability"}
		if err != nil {
			part.Error = err.Error()
		} else {
			var data map[string]any
			if json.Unmarshal(body, &data) != nil {
				part.Error = "Invalid catalog response"
			} else {
				provider := "openlibrary"
				if mediaType == "music" {
					provider = "musicbrainz"
				}
				if items, ok := data["results"].([]any); ok {
					for _, raw := range items {
						if item, ok := raw.(map[string]any); ok {
							id, _ := item["foreign_id"].(string)
							item["catalog_ref"] = request.CatalogRef{Provider: provider, ID: strings.TrimPrefix(id, "ol:")}
							delete(item, "foreign_id")
						}
					}
				}
				part.Results = data
			}
		}
		public <- part
	}()
	if params.Catalog == "all" {
		part := section{Source: "library", Scope: "Selected service catalog search; an empty result does not rule out another catalog"}
		if mediaType == "book" {
			rows, err := s.request.SearchBooksForUserInInstance(userID, params.Query, params.InstanceID)
			if err != nil {
				part.Error = err.Error()
			} else {
				part.Results = rows
			}
		} else {
			rows, err := s.request.SearchAlbumsForUserInInstance(userID, params.Query, params.InstanceID)
			if err != nil {
				part.Error = err.Error()
			} else {
				part.Results = rows
			}
		}
		sections = append(sections, part)
	}
	sections = append(sections, <-public)
	body, _ := json.Marshal(sections)
	return &ToolResult{Text: string(body)}, nil
}

func retiredBookCatalogResult() *ToolResult {
	data, _ := json.Marshal(bookdiscovery.Retirement())
	return &ToolResult{Text: string(data)}
}
