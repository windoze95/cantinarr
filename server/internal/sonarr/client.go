package sonarr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	arrcommon "github.com/windoze95/cantinarr-server/internal/arr"
	"github.com/windoze95/cantinarr-server/internal/httpx"
	"github.com/windoze95/cantinarr-server/internal/transporterr"
)

// ErrCustomFormatsNotFound reports a 404 from the custom format endpoint. It
// is deliberately not called "unsupported": Sonarr v3 genuinely lacks the
// endpoint (custom formats arrived in v4), but an instance URL missing the
// service's URL base 404s identically, so callers must present both causes
// rather than diagnose one.
var ErrCustomFormatsNotFound = errors.New("sonarr: the custom format endpoint returned 404")

const maxJSONResponseBytes int64 = 32 << 20

var errResponseTooLarge = errors.New("sonarr response exceeds 32 MiB")

// decodeResponse bounds decoded arr data even when the upstream response is
// chunked or decompressed by the transport and has no Content-Length.
func decodeResponse(resp *http.Response, out any) error {
	return decodeBoundedResponse(resp, out, maxJSONResponseBytes)
}

func decodeBoundedResponse(resp *http.Response, out any, maxBytes int64) error {
	if resp.ContentLength > maxBytes {
		return errResponseTooLarge
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxBytes + 1}
	err := json.NewDecoder(limited).Decode(out)
	if limited.N == 0 {
		return errResponseTooLarge
	}
	return err
}

func decodeSingleResponse(resp *http.Response, out any) error {
	if resp.ContentLength > maxJSONResponseBytes {
		return errResponseTooLarge
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxJSONResponseBytes + 1}
	decoder := json.NewDecoder(limited)
	if err := decoder.Decode(out); err != nil {
		return err
	}
	err := decoder.Decode(new(json.RawMessage))
	if limited.N == 0 {
		return errResponseTooLarge
	}
	if err != io.EOF {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

type Client struct {
	baseURL        string
	apiKey         string
	httpClient     *http.Client
	seriesLocation *SeriesLocation
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: baseURL,
		apiKey:  apiKey,
		httpClient: &http.Client{
			Transport:     httpx.Internal(),
			Timeout:       30 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// WithMutationGuard checks immediately before every consequential request.
func (c *Client) WithMutationGuard(check func() error) *Client {
	clone := *c
	client := *c.httpClient
	client.Transport = mutationGuard{base: client.Transport, check: check}
	clone.httpClient = &client
	return &clone
}

type mutationGuard struct {
	base  http.RoundTripper
	check func() error
}

// Keep local guard decisions distinguishable from upstream transport errors.
type mutationGuardError struct{ cause error }

func (e *mutationGuardError) Error() string { return e.cause.Error() }
func (e *mutationGuardError) Unwrap() error { return e.cause }

// IsMutationBlocked reports that a local guard rejected a write before it
// reached Sonarr. A failed upstream response cannot prove this.
func IsMutationBlocked(err error) bool {
	var guard *mutationGuardError
	return errors.As(err, &guard)
}

func (g mutationGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if err := g.check(); err != nil {
			return nil, &mutationGuardError{cause: err}
		}
	}
	return g.base.RoundTrip(r)
}

type Series struct {
	ID               int           `json:"id"`
	Title            string        `json:"title"`
	TvdbID           int           `json:"tvdbId"`
	QualityProfileID int           `json:"qualityProfileId"`
	TmdbID           int           `json:"tmdbId"`
	Certification    string        `json:"certification"`
	Genres           []string      `json:"genres"`
	Year             int           `json:"year"`
	Overview         string        `json:"overview,omitempty"`
	FirstAired       string        `json:"firstAired,omitempty"`
	ImdbID           string        `json:"imdbId,omitempty"`
	Images           []SeriesImage `json:"images,omitempty"`
	// Sonarr clears addOptions only after its initial refresh and post-add
	// monitoring have finished. Episode-only corrections wait for that fence.
	AddOptions json.RawMessage `json:"addOptions"`
	// Runtime is the show's own per-episode runtime in minutes — the honest
	// baseline the truncated-import sentinel judges an imported file against.
	Runtime        int               `json:"runtime"`
	Monitored      bool              `json:"monitored"`
	RootFolderPath string            `json:"rootFolderPath,omitempty"`
	Statistics     *SeriesStatistics `json:"statistics,omitempty"`
	// Seasons carries Sonarr's per-season monitoring + statistics, used to
	// drive per-season availability in the request UI.
	Seasons []SeasonResource `json:"seasons,omitempty"`
}

type SeriesImage struct {
	CoverType string `json:"coverType"`
	RemoteURL string `json:"remoteUrl"`
}

// SeriesStatistics is the series-wide episode rollup Sonarr returns on a
// series. Episode counts only cover monitored episodes (plus ones with files),
// so PercentOfEpisodes reads 100 for a series whose few monitored episodes are
// all downloaded — availability checks that must not be fooled by partial
// monitoring should use TotalEpisodeCount.
type SeriesStatistics struct {
	EpisodeFileCount  int     `json:"episodeFileCount"`
	EpisodeCount      int     `json:"episodeCount"`
	TotalEpisodeCount int     `json:"totalEpisodeCount"`
	SizeOnDisk        int64   `json:"sizeOnDisk"`
	PercentOfEpisodes float64 `json:"percentOfEpisodes"`
}

// SeasonResource is one entry of a series' seasons[] array: its number, whether
// Sonarr is monitoring it, and (when the series is in the library) its episode
// statistics.
type SeasonResource struct {
	SeasonNumber int               `json:"seasonNumber"`
	Monitored    bool              `json:"monitored"`
	Statistics   *SeasonStatistics `json:"statistics,omitempty"`
}

// SeasonStatistics is the per-season episode rollup Sonarr returns on a season.
type SeasonStatistics struct {
	EpisodeFileCount  int     `json:"episodeFileCount"`
	EpisodeCount      int     `json:"episodeCount"`
	TotalEpisodeCount int     `json:"totalEpisodeCount"`
	SizeOnDisk        int64   `json:"sizeOnDisk"`
	PercentOfEpisodes float64 `json:"percentOfEpisodes"`
}

type QualityProfile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type RootFolder struct {
	ID   int    `json:"id"`
	Path string `json:"path"`
}

type LookupResult struct {
	Title  string `json:"title"`
	TvdbID int    `json:"tvdbId"`
	Year   int    `json:"year"`
	Images []struct {
		CoverType string `json:"coverType"`
		RemoteURL string `json:"remoteUrl"`
	} `json:"images"`
	// Seasons is the season list Sonarr's metadata knows for the series, used
	// to seed per-season monitored flags on an explicit-season add.
	Seasons []SeasonResource `json:"seasons"`
}

type AddSeriesRequest struct {
	Title            string `json:"title"`
	TvdbID           int    `json:"tvdbId"`
	Year             int    `json:"year"`
	QualityProfileID int    `json:"qualityProfileId"`
	RootFolderPath   string `json:"rootFolderPath"`
	Monitored        bool   `json:"monitored"`
	SeasonFolder     bool   `json:"seasonFolder"`
	MonitorNewItems  string `json:"monitorNewItems,omitempty"`
	// Seasons carries explicit per-season monitored flags applied at add time.
	// Sonarr keeps them through its add + metadata refresh, so this is the
	// reliable way to add a series watching an arbitrary set of seasons; leave
	// AddOptions.Monitor empty when using it (Sonarr then monitors episodes to
	// match the season flags).
	Seasons    []SeasonResource `json:"seasons,omitempty"`
	AddOptions struct {
		SearchForMissingEpisodes bool `json:"searchForMissingEpisodes"`
		// Monitor is Sonarr's monitor scope applied at add time: one of
		// all/future/missing/existing/firstSeason/lastSeason/pilot/none.
		// Empty means episode monitoring follows the seasons[].monitored flags.
		Monitor string `json:"monitor,omitempty"`
	} `json:"addOptions"`
}

type QueueItem struct {
	SeriesID  int     `json:"seriesId"`
	EpisodeID int     `json:"episodeId"`
	Title     string  `json:"title"`
	Status    string  `json:"status"`
	Sizeleft  float64 `json:"sizeleft"`
	Size      float64 `json:"size"`
}

// do executes a request with an optional JSON body, fails on non-2xx status,
// and decodes JSON into out when out is non-nil. Upstream error bodies are
// deliberately excluded because they can contain credentials or signed URLs.
func (c *Client) do(method, path string, body, out any) error {
	return c.doWith(c.httpClient, method, path, body, out)
}

func (c *Client) doWith(client *http.Client, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request body: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		var guard *mutationGuardError
		if errors.As(err, &guard) {
			return guard
		}
		// Transport errors embed the full request URL (and DNS failures repeat
		// the hostname). These errors surface beyond admins — e.g. in request
		// failures — so summarize them host-free like the status branch below.
		requestPath, _, _ := strings.Cut(path, "?")
		return fmt.Errorf("sonarr %s %s: %s", method, requestPath, transporterr.Summarize(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		requestPath, _, _ := strings.Cut(path, "?")
		return fmt.Errorf("sonarr %s %s returned status %d", method, requestPath, resp.StatusCode)
	}
	if out != nil {
		if err := decodeResponse(resp, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

func (c *Client) doRequest(method, path string) (*http.Response, error) {
	return c.doRequestContext(context.Background(), method, path)
}

func (c *Client) doRequestContext(ctx context.Context, method, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Host-free, like doWith: transport errors embed the full request URL.
		requestPath, _, _ := strings.Cut(path, "?")
		return nil, fmt.Errorf("sonarr %s %s: %s", method, requestPath, transporterr.Summarize(err))
	}
	return resp, nil
}

func (c *Client) LookupByTVDB(tvdbID int) (*LookupResult, error) {
	var results []LookupResult
	if err := c.do("GET", fmt.Sprintf("/api/v3/series/lookup?term=tvdb:%d", tvdbID), nil, &results); err != nil {
		return nil, err
	}
	var match *LookupResult
	for i := range results {
		if results[i].TvdbID == tvdbID {
			if match != nil {
				return nil, fmt.Errorf("ambiguous results for TVDB ID %d", tvdbID)
			}
			match = &results[i]
		}
	}
	if match == nil {
		return nil, fmt.Errorf("no verified results for TVDB ID %d", tvdbID)
	}
	return match, nil
}

// LookupByTitle returns Sonarr's metadata search results for a text term, in
// relevance order. Text search is fuzzy and same-titled series are distinct
// records (a reboot vs the original), so callers must verify identity (year,
// ids) against the result they pick — never act on the ordering alone.
func (c *Client) LookupByTitle(title string) ([]LookupResult, error) {
	var results []LookupResult
	if err := c.do("GET", "/api/v3/series/lookup?term="+url.QueryEscape(title), nil, &results); err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("no results found for title %q", title)
	}
	return results, nil
}

func (c *Client) GetSeries(id int) (*Series, error) {
	return c.GetSeriesContext(context.Background(), id)
}

// GetSeriesContext bounds optional presentation reads to the caller's lifetime.
func (c *Client) GetSeriesContext(ctx context.Context, id int) (*Series, error) {
	resp, err := c.doRequestContext(ctx, "GET", fmt.Sprintf("/api/v3/series/%d", id))
	if err != nil {
		return nil, fmt.Errorf("sonarr get series: %w", err)
	}
	defer resp.Body.Close()

	var series Series
	if err := decodeResponse(resp, &series); err != nil {
		return nil, fmt.Errorf("decode sonarr series: %w", err)
	}
	return &series, nil
}

func (c *Client) GetSeriesByTVDB(tvdbID int) (*Series, error) {
	series, err := c.GetSeriesLocationByTVDB(tvdbID)
	if series == nil || err != nil {
		return nil, err
	}
	return &series.Series, nil
}

// SeriesLocation is only used by the server when verifying or preserving a
// title's filesystem location. The general series projection omits its path.
type SeriesLocation struct {
	Series
	Path string `json:"path"`
}

func (c *Client) GetSeriesLocationByTVDB(tvdbID int) (*SeriesLocation, error) {
	resp, err := c.doRequest("GET", fmt.Sprintf("/api/v3/series?tvdbId=%d", tvdbID))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sonarr GET /api/v3/series returned status %d", resp.StatusCode)
	}
	var series []SeriesLocation
	if err := decodeSingleResponse(resp, &series); err != nil {
		return nil, err
	}
	if series == nil {
		return nil, fmt.Errorf("library did not return a series list")
	}
	if len(series) == 0 {
		return nil, nil
	}
	if len(series) != 1 || series[0].TvdbID != tvdbID || series[0].ID <= 0 {
		return nil, fmt.Errorf("library returned an unverified TVDB identity")
	}
	return &series[0], nil
}

func (c *Client) GetQualityProfiles() ([]QualityProfile, error) {
	resp, err := c.doRequest("GET", "/api/v3/qualityprofile")
	if err != nil {
		return nil, fmt.Errorf("sonarr quality profiles: %w", err)
	}
	defer resp.Body.Close()

	var profiles []QualityProfile
	if err := decodeResponse(resp, &profiles); err != nil {
		return nil, fmt.Errorf("decode quality profiles: %w", err)
	}
	return profiles, nil
}

// GetQualityProfilesRaw returns every quality profile exactly as Sonarr sent
// it. Settings objects must round-trip verbatim on a future PUT (modeling and
// re-serializing them risks losing fields Sonarr requires), so callers decode
// only the fields they need from each raw object.
func (c *Client) GetQualityProfilesRaw() ([]json.RawMessage, error) {
	return c.GetQualityProfilesRawContext(context.Background())
}

func (c *Client) GetQualityProfilesRawContext(ctx context.Context) ([]json.RawMessage, error) {
	resp, err := c.doRequestContext(ctx, "GET", "/api/v3/qualityprofile")
	if err != nil {
		return nil, fmt.Errorf("sonarr quality profiles: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sonarr GET /api/v3/qualityprofile returned status %d", resp.StatusCode)
	}
	var profiles []json.RawMessage
	if err := decodeResponse(resp, &profiles); err != nil {
		return nil, fmt.Errorf("decode quality profiles: %w", err)
	}
	return profiles, nil
}

// UpdateQualityProfileRaw fully replaces one credential-free quality profile.
func (c *Client) UpdateQualityProfileRaw(id int, body json.RawMessage) (json.RawMessage, error) {
	return c.UpdateQualityProfileRawContext(context.Background(), id, body)
}

func (c *Client) UpdateQualityProfileRawContext(ctx context.Context, id int, body json.RawMessage) (json.RawMessage, error) {
	path := fmt.Sprintf("/api/v3/qualityprofile/%d", id)
	raw, _, err := arrcommon.DoSettingsWrite(ctx, c.httpClient, "sonarr", c.baseURL, c.apiKey, http.MethodPut, path, body)
	return raw, err
}

// GetLanguagesRawContext returns Sonarr's live language catalog. Language IDs
// may vary by service and version, so callers resolve names from this catalog
// instead of hardcoding or reusing an ID from another arr.
func (c *Client) GetLanguagesRawContext(ctx context.Context) ([]json.RawMessage, error) {
	resp, err := c.doRequestContext(ctx, http.MethodGet, "/api/v3/language")
	if err != nil {
		return nil, fmt.Errorf("sonarr languages: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sonarr GET /api/v3/language returned status %d", resp.StatusCode)
	}
	var languages []json.RawMessage
	if err := decodeResponse(resp, &languages); err != nil {
		return nil, fmt.Errorf("decode sonarr languages: %w", err)
	}
	return languages, nil
}

// GetCustomFormatsRaw returns every custom format exactly as Sonarr sent it,
// verbatim for the same round-trip reason as GetQualityProfilesRaw. A 404
// maps to ErrCustomFormatsNotFound.
func (c *Client) GetCustomFormatsRaw() ([]json.RawMessage, error) {
	return c.GetCustomFormatsRawContext(context.Background())
}

// GetCustomFormatsRawContext is the cancellation-aware mutation preflight.
func (c *Client) GetCustomFormatsRawContext(ctx context.Context) ([]json.RawMessage, error) {
	resp, err := c.doRequestContext(ctx, "GET", "/api/v3/customformat")
	if err != nil {
		return nil, fmt.Errorf("sonarr custom formats: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrCustomFormatsNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sonarr GET /api/v3/customformat returned status %d", resp.StatusCode)
	}
	var formats []json.RawMessage
	if err := decodeResponse(resp, &formats); err != nil {
		return nil, fmt.Errorf("decode custom formats: %w", err)
	}
	return formats, nil
}

// CreateCustomFormatRaw creates one credential-free custom-format object. Its
// dedicated write path is the only Sonarr client path allowed to surface the
// typed, redacted validation details from an HTTP 400 response.
func (c *Client) CreateCustomFormatRaw(body json.RawMessage) (json.RawMessage, error) {
	return c.CreateCustomFormatRawContext(context.Background(), body)
}

func (c *Client) CreateCustomFormatRawContext(ctx context.Context, body json.RawMessage) (json.RawMessage, error) {
	raw, _, err := arrcommon.DoSettingsWrite(ctx, c.httpClient, "sonarr", c.baseURL, c.apiKey, http.MethodPost, "/api/v3/customformat", body)
	return raw, err
}

// UpdateCustomFormatRaw fully replaces one custom-format object.
func (c *Client) UpdateCustomFormatRaw(id int, body json.RawMessage) (json.RawMessage, error) {
	return c.UpdateCustomFormatRawContext(context.Background(), id, body)
}

func (c *Client) UpdateCustomFormatRawContext(ctx context.Context, id int, body json.RawMessage) (json.RawMessage, error) {
	path := fmt.Sprintf("/api/v3/customformat/%d", id)
	raw, _, err := arrcommon.DoSettingsWrite(ctx, c.httpClient, "sonarr", c.baseURL, c.apiKey, http.MethodPut, path, body)
	return raw, err
}

func (c *Client) GetRootFolders() ([]RootFolder, error) {
	resp, err := c.doRequest("GET", "/api/v3/rootfolder")
	if err != nil {
		return nil, fmt.Errorf("sonarr root folders: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sonarr GET /api/v3/rootfolder returned status %d", resp.StatusCode)
	}
	var folders []RootFolder
	if err := decodeSingleResponse(resp, &folders); err != nil {
		return nil, fmt.Errorf("decode root folders: %w", err)
	}
	return folders, nil
}

func (c *Client) AddSeries(addReq *AddSeriesRequest) (*SeriesLocation, error) {
	body, err := json.Marshal(addReq)
	if err != nil {
		return nil, fmt.Errorf("marshal add series: %w", err)
	}

	req, err := http.NewRequest("POST", c.baseURL+"/api/v3/series", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create add request: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// Host-free: this error reaches requesters through request failures.
		var guard *mutationGuardError
		if errors.As(err, &guard) {
			return nil, guard
		}
		return nil, fmt.Errorf("sonarr add series: %s", transporterr.Summarize(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("sonarr add series returned status %d", resp.StatusCode)
	}
	var series SeriesLocation
	if err := decodeSingleResponse(resp, &series); err != nil || series.ID <= 0 || series.TvdbID != addReq.TvdbID {
		// A successful add can return without a usable representation.
		// The caller can still reconcile it via the live parent.
		return nil, nil
	}
	return &series, nil
}

// UpdateSeriesMonitoring sets a series' monitored flag and the monitored flag
// of each season present in seasonMonitored (seasons absent from the map keep
// their current flag). It round-trips the full series JSON (GET → patch → PUT)
// so no fields Sonarr requires are dropped. Sonarr's series update also syncs
// episode monitoring for any season whose flag CHANGES — but only for those, so
// callers that need episodes of an already-monitored season watched must set
// them explicitly via SetEpisodesMonitored.
//
// Deliberately NOT implemented with /seasonpass: that endpoint requires a
// monitoringOptions.monitor scope, and every scope rewrites episode monitoring
// series-wide ("none" even unmonitors the series and every episode in it).
func (c *Client) UpdateSeriesMonitoring(seriesID int, seriesMonitored bool, seasonMonitored map[int]bool) error {
	var raw map[string]json.RawMessage
	if err := c.do("GET", fmt.Sprintf("/api/v3/series/%d", seriesID), nil, &raw); err != nil {
		return fmt.Errorf("sonarr get series: %w", err)
	}
	if expected := c.seriesLocation; expected != nil {
		payload, err := json.Marshal(raw)
		if err != nil {
			return err
		}
		var location SeriesLocation
		if err := json.Unmarshal(payload, &location); err != nil {
			return err
		}
		if !expected.SameLocation(&location) {
			return ErrSeriesLocationChanged
		}
	}
	monitored, err := json.Marshal(seriesMonitored)
	if err != nil {
		return fmt.Errorf("encode monitored flag: %w", err)
	}
	raw["monitored"] = monitored
	if seasonsRaw, ok := raw["seasons"]; ok {
		var seasons []map[string]json.RawMessage
		if err := json.Unmarshal(seasonsRaw, &seasons); err != nil {
			return fmt.Errorf("decode series seasons: %w", err)
		}
		for _, season := range seasons {
			if season == nil {
				continue
			}
			var num int
			if err := json.Unmarshal(season["seasonNumber"], &num); err != nil {
				continue
			}
			if want, ok := seasonMonitored[num]; ok {
				flag, err := json.Marshal(want)
				if err != nil {
					return fmt.Errorf("encode season monitored flag: %w", err)
				}
				season["monitored"] = flag
			}
		}
		patched, err := json.Marshal(seasons)
		if err != nil {
			return fmt.Errorf("encode series seasons: %w", err)
		}
		raw["seasons"] = patched
	}
	if err := c.do("PUT", fmt.Sprintf("/api/v3/series/%d", seriesID), raw, nil); err != nil {
		return fmt.Errorf("sonarr update series: %w", err)
	}
	return nil
}

var ErrSeriesLocationChanged = errors.New("series location or identity changed before monitoring")

func (s *SeriesLocation) SameLocation(other *SeriesLocation) bool {
	return other != nil && s.ID == other.ID && s.TvdbID == other.TvdbID &&
		s.Path == other.Path && s.RootFolderPath == other.RootFolderPath
}

// WithSeriesLocation preserves the location in a full-object monitoring PUT.
// The request mutation guard separately verifies this identity against Sonarr
// again immediately before sending that payload.
func (c *Client) WithSeriesLocation(expected *SeriesLocation) *Client {
	clone := *c
	clone.seriesLocation = expected
	return &clone
}

// SetEpisodesMonitored sets the monitored flag on the given episodes. A no-op
// for an empty id list.
func (c *Client) SetEpisodesMonitored(episodeIDs []int, monitored bool) error {
	if len(episodeIDs) == 0 {
		return nil
	}
	body := map[string]any{"episodeIds": episodeIDs, "monitored": monitored}
	if err := c.do("PUT", "/api/v3/episode/monitor", body, nil); err != nil {
		return fmt.Errorf("sonarr set episodes monitored: %w", err)
	}
	return nil
}

// GetQueue returns the lean queue view as one complete bounded page. It used
// to issue an unpaged read, which Sonarr answers with its default page of 10
// rows — a silently truncated queue for any instance downloading more than
// that. includeUnknownSeriesItems keeps rows Sonarr could not match to a
// library series visible; consumers must treat SeriesID 0 as unmatched.
func (c *Client) GetQueue() ([]QueueItem, error) {
	var queueResp struct {
		TotalRecords int         `json:"totalRecords"`
		Records      []QueueItem `json:"records"`
	}
	path := fmt.Sprintf("/api/v3/queue?page=1&pageSize=%d&includeSeries=true&includeUnknownSeriesItems=true&sortKey=id&sortDirection=ascending", queueMaxRecords)
	if err := c.do("GET", path, nil, &queueResp); err != nil {
		return nil, fmt.Errorf("sonarr queue: %w", err)
	}
	if queueResp.TotalRecords < 0 || queueResp.TotalRecords > queueMaxRecords {
		return nil, fmt.Errorf("sonarr queue snapshot incomplete: invalid or oversized total %d (safety cap %d)", queueResp.TotalRecords, queueMaxRecords)
	}
	if len(queueResp.Records) != queueResp.TotalRecords {
		return nil, fmt.Errorf("sonarr queue snapshot incomplete: received %d of %d records in bounded page", len(queueResp.Records), queueResp.TotalRecords)
	}
	return queueResp.Records, nil
}

// SeriesContext is the lean series object embedded in queue/history/calendar records.
type SeriesContext struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Year   int    `json:"year"`
	TvdbID int    `json:"tvdbId"`
	TmdbID int    `json:"tmdbId"`
}

// EpisodeContext is the lean episode object embedded in queue/history records.
type EpisodeContext struct {
	ID            int        `json:"id"`
	SeriesID      int        `json:"seriesId"`
	SeasonNumber  int        `json:"seasonNumber"`
	EpisodeNumber int        `json:"episodeNumber"`
	EpisodeFileID *int       `json:"episodeFileId"`
	HasFile       *bool      `json:"hasFile"`
	Title         string     `json:"title"`
	AirDateUtc    *time.Time `json:"airDateUtc,omitempty"`
}

// Season zero is specials; missing season metadata must not identify a pack
// of specials. This lean type is used only for embedded provider evidence.
func (e *EpisodeContext) UnmarshalJSON(data []byte) error {
	type episode EpisodeContext
	value := episode{SeasonNumber: -1}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*e = EpisodeContext(value)
	return nil
}

// QueueObservation is shared by the poller and synchronous recovery preflight.
func (item DetailedQueueItem) QueueObservation() arrcommon.QueueObservation {
	media := arrcommon.QueueMediaContext{QueueID: item.ID, Title: item.Title}
	if item.Series != nil {
		media.Title, media.TmdbID, media.TvdbID = item.Series.Title, item.Series.TmdbID, item.Series.TvdbID
	}
	if ep := item.Episode; ep != nil {
		media.SeasonNumber, media.EpisodeNumber = ep.SeasonNumber, ep.EpisodeNumber
		if item.SeriesID > 0 && item.Series != nil && item.Series.ID == item.SeriesID &&
			ep.SeriesID == item.SeriesID && ep.ID > 0 && ep.ID == item.EpisodeID && ep.SeasonNumber >= 0 && ep.EpisodeNumber > 0 {
			media.SeriesID, media.EpisodeID = item.SeriesID, item.EpisodeID
			media.DownloadClient = item.DownloadClient
		}
	}
	var messages []arrcommon.StatusMessage
	for _, m := range item.StatusMessages {
		messages = append(messages, arrcommon.StatusMessage{Title: m.Title, Messages: m.Messages})
	}
	signal := arrcommon.QueueSignal{Status: item.Status, TrackedDownloadStatus: item.TrackedDownloadStatus,
		TrackedDownloadState: item.TrackedDownloadState, ErrorMessage: item.ErrorMessage, StatusMessages: messages,
		Size: item.Size, SizeLeft: item.Sizeleft, Protocol: item.Protocol, MediaFileID: item.FileIDAtSnapshot(), EpisodeAirsAt: item.AirTimeAtSnapshot()}
	return arrcommon.QueueObservation{DownloadID: item.DownloadID, Media: media, Signal: signal, Diagnosis: arrcommon.Diagnose(signal),
		FileIDAtSnapshot: signal.MediaFileID, AddedAt: item.Added}
}

type DetailedQueueItem struct {
	ID                    int        `json:"id"`
	SeriesID              int        `json:"seriesId"`
	EpisodeID             int        `json:"episodeId"`
	Title                 string     `json:"title"`
	Status                string     `json:"status"`
	TrackedDownloadStatus string     `json:"trackedDownloadStatus"`
	TrackedDownloadState  string     `json:"trackedDownloadState"`
	Timeleft              string     `json:"timeleft"`
	Size                  float64    `json:"size"`
	Sizeleft              float64    `json:"sizeleft"`
	DownloadClient        string     `json:"downloadClient"`
	DownloadID            string     `json:"downloadId"`
	Indexer               string     `json:"indexer"`
	Protocol              string     `json:"protocol"`
	Added                 *time.Time `json:"added"`
	EpisodeHasFile        *bool      `json:"episodeHasFile"`
	ErrorMessage          string     `json:"errorMessage"`
	StatusMessages        []struct {
		Title    string   `json:"title"`
		Messages []string `json:"messages"`
	} `json:"statusMessages"`
	Series  *SeriesContext  `json:"series,omitempty"`
	Episode *EpisodeContext `json:"episode,omitempty"`
}

// AirTimeAtSnapshot exposes a date only for a consistently identified episode.
func (item DetailedQueueItem) AirTimeAtSnapshot() *time.Time {
	if item.SeriesID <= 0 || item.EpisodeID <= 0 || item.Episode == nil ||
		item.Episode.ID != item.EpisodeID || item.Episode.SeriesID != item.SeriesID ||
		item.Episode.SeasonNumber < 0 || item.Episode.EpisodeNumber <= 0 {
		return nil
	}
	return item.Episode.AirDateUtc
}

// FileIDAtSnapshot returns the exact embedded episode's file ID only when
// Sonarr supplied consistent queue, series, episode, and file-state identity.
// Zero means known absent. Top-level episodeHasFile alone is ambiguous.
func (item DetailedQueueItem) FileIDAtSnapshot() *int64 {
	if item.Series == nil || item.Episode == nil || item.SeriesID <= 0 || item.EpisodeID <= 0 ||
		item.Series.ID != item.SeriesID || item.Series.TvdbID <= 0 ||
		item.Episode.ID != item.EpisodeID || item.Episode.SeriesID != item.SeriesID ||
		item.Episode.EpisodeNumber <= 0 || item.Episode.EpisodeFileID == nil || *item.Episode.EpisodeFileID < 0 {
		return nil
	}
	fileID := int64(*item.Episode.EpisodeFileID)
	hasFile := fileID > 0
	if (item.Episode.HasFile != nil && *item.Episode.HasFile != hasFile) ||
		(item.EpisodeHasFile != nil && *item.EpisodeHasFile != hasFile) {
		return nil
	}
	return &fileID
}

// queueMaxRecords is both the requested single-page size and a safety cap.
// Offset pagination can mix queue generations during same-count churn, so a
// multi-page read is never accepted as an authoritative absence witness.
const queueMaxRecords = 1000

// GetQueueDetailed returns one bounded, internally consistent queue page with
// series/episode context. A server that clamps/truncates it fails closed.
func (c *Client) GetQueueDetailed() ([]DetailedQueueItem, error) {
	var resp struct {
		TotalRecords *int                `json:"totalRecords"`
		Records      []DetailedQueueItem `json:"records"`
	}
	// includeUnknownSeriesItems: without it Sonarr silently drops queue rows it
	// could not match to a library series — exactly the rows most likely to be
	// stuck — before the completeness checks below ever see them.
	path := fmt.Sprintf("/api/v3/queue?page=1&pageSize=%d&includeSeries=true&includeEpisode=true&includeUnknownSeriesItems=true&sortKey=id&sortDirection=ascending", queueMaxRecords)
	if err := c.do("GET", path, nil, &resp); err != nil {
		return nil, fmt.Errorf("sonarr queue: %w", err)
	}
	if resp.TotalRecords == nil || resp.Records == nil {
		return nil, fmt.Errorf("sonarr queue snapshot incomplete: missing count or records")
	}
	if *resp.TotalRecords < 0 || *resp.TotalRecords > queueMaxRecords || len(resp.Records) != *resp.TotalRecords {
		return nil, fmt.Errorf("sonarr queue snapshot incomplete: received %d of %d records in bounded page", len(resp.Records), *resp.TotalRecords)
	}
	seenIDs := make(map[int]struct{})
	for _, item := range resp.Records {
		if item.ID <= 0 {
			return nil, fmt.Errorf("sonarr queue snapshot incomplete: record has invalid id")
		}
		if _, duplicate := seenIDs[item.ID]; duplicate {
			return nil, fmt.Errorf("sonarr queue snapshot incomplete: duplicate record id %d", item.ID)
		}
		seenIDs[item.ID] = struct{}{}
	}
	return resp.Records, nil
}

// RemoveQueueItem removes an item from the download queue. removeFromClient
// also deletes the download from the client; blocklist prevents the release
// from being grabbed again; skipRedownload suppresses the automatic re-search
// that a blocklist would otherwise trigger; changeCategory hands the download
// to the client's post-import category instead of removing it.
func (c *Client) RemoveQueueItem(id int, removeFromClient, blocklist, skipRedownload, changeCategory bool) error {
	path := fmt.Sprintf("/api/v3/queue/%d?removeFromClient=%t&blocklist=%t&skipRedownload=%t&changeCategory=%t",
		id, removeFromClient, blocklist, skipRedownload, changeCategory)
	if err := c.do("DELETE", path, nil, nil); err != nil {
		return fmt.Errorf("sonarr remove queue item: %w", err)
	}
	return nil
}

type HistoryRecord struct {
	ID          int64             `json:"id"`
	EpisodeID   int               `json:"episodeId"`
	SeriesID    int               `json:"seriesId"`
	EventType   string            `json:"eventType"`
	SourceTitle string            `json:"sourceTitle"`
	Date        time.Time         `json:"date"`
	DownloadID  string            `json:"downloadId"`
	Data        map[string]string `json:"data"`
	Quality     struct {
		Quality struct {
			Name string `json:"name"`
		} `json:"quality"`
	} `json:"quality"`
	Series  *SeriesContext  `json:"series,omitempty"`
	Episode *EpisodeContext `json:"episode,omitempty"`
}

// GetHistory returns the most recent history records (grabs, imports, failures).
func (c *Client) GetHistory(pageSize int) ([]HistoryRecord, error) {
	var resp struct {
		Records []HistoryRecord `json:"records"`
	}
	path := fmt.Sprintf("/api/v3/history?page=1&pageSize=%d&sortKey=date&sortDirection=descending&includeSeries=true&includeEpisode=true", pageSize)
	if err := c.do("GET", path, nil, &resp); err != nil {
		return nil, fmt.Errorf("sonarr history: %w", err)
	}
	return resp.Records, nil
}

// GetSeriesHistory returns the history Sonarr still holds for one series —
// every grab, import and failure — optionally narrowed to a single season.
// Prefer it over GetHistory whenever the caller knows the series: GetHistory
// reads one page of the GLOBAL log, so a busy instance buries a title's records
// within hours, while this endpoint filters server-side and reaches records
// months old.
//
// /history/series answers with a bare JSON array, not the paged envelope the
// /history endpoint uses, so there is no records wrapper to unwrap and no
// server-side page size to ask for. pageSize is therefore a purely client-side
// cap on how many of the returned records (newest first, the order Sonarr sends
// them in) the caller wants back; pageSize <= 0 returns all of them.
//
// Only a positive seasonNumber narrows the read — 0 asks for the whole series
// rather than for Specials, which is what every caller here wants.
func (c *Client) GetSeriesHistory(seriesID, seasonNumber, pageSize int) ([]HistoryRecord, error) {
	path := fmt.Sprintf("/api/v3/history/series?seriesId=%d&includeSeries=true&includeEpisode=true", seriesID)
	if seasonNumber > 0 {
		path += fmt.Sprintf("&seasonNumber=%d", seasonNumber)
	}
	var records []HistoryRecord
	if err := c.do("GET", path, nil, &records); err != nil {
		return nil, fmt.Errorf("sonarr series history: %w", err)
	}
	if pageSize > 0 && len(records) > pageSize {
		records = records[:pageSize]
	}
	return records, nil
}

func (c *Client) GetImportHistory(episodeID int, downloadID string, pageSize int) ([]HistoryRecord, error) {
	var resp struct {
		TotalRecords *int            `json:"totalRecords"`
		Records      []HistoryRecord `json:"records"`
	}
	path := fmt.Sprintf("/api/v3/history?page=1&pageSize=%d&sortKey=date&sortDirection=descending&includeSeries=true&includeEpisode=true&eventType=3&episodeId=%d&downloadId=%s",
		pageSize, episodeID, url.QueryEscape(downloadID))
	if err := c.do("GET", path, nil, &resp); err != nil {
		return nil, fmt.Errorf("sonarr import history: %w", err)
	}
	if resp.TotalRecords == nil || resp.Records == nil || *resp.TotalRecords > pageSize || *resp.TotalRecords != len(resp.Records) {
		return nil, fmt.Errorf("sonarr import history incomplete: expected a complete bounded page")
	}
	return resp.Records, nil
}

// GrabProvenance reports how the *newest* grab of this download came about —
// the grab that put the item currently in the queue there. Radarr stamps a
// releaseSource on every grabbed history event: "Rss" means it found the
// release on its own because it beat what the library already had; anything
// else ("Search", "UserInvokedSearch", "InteractiveSearch", "ReleasePush")
// means something went looking. An empty string means unknown, which callers
// must treat as "assume a search was involved" rather than guessing.
//
// One download can carry several grab records (a re-grab of the same release
// makes another), so newest-first ordering is load-bearing.
func (c *Client) GrabProvenance(episodeID int, downloadID string) (string, error) {
	var resp struct {
		Records []HistoryRecord `json:"records"`
	}
	path := fmt.Sprintf("/api/v3/history?page=1&pageSize=10&sortKey=date&sortDirection=descending&eventType=1&episodeId=%d&downloadId=%s",
		episodeID, url.QueryEscape(downloadID))
	if err := c.do("GET", path, nil, &resp); err != nil {
		return "", fmt.Errorf("sonarr grab provenance: %w", err)
	}
	for _, record := range resp.Records {
		for key, value := range record.Data {
			if strings.EqualFold(key, "releaseSource") {
				return value, nil
			}
		}
	}
	return "", nil
}

// GetImportHistorySince returns the completed-import history records dated
// after since, newest first, read from one bounded page. complete reports
// whether that page provably covered the whole window: it reached a record at
// or before since, or it held every record the instance has. Callers must
// treat an incomplete window as "more imports than one page can enumerate",
// never as an empty one.
func (c *Client) GetImportHistorySince(since time.Time, pageSize int) (inWindow []HistoryRecord, complete bool, err error) {
	var resp struct {
		TotalRecords int             `json:"totalRecords"`
		Records      []HistoryRecord `json:"records"`
	}
	path := fmt.Sprintf("/api/v3/history?page=1&pageSize=%d&sortKey=date&sortDirection=descending&includeSeries=true&includeEpisode=true&eventType=3", pageSize)
	if err := c.do("GET", path, nil, &resp); err != nil {
		return nil, false, fmt.Errorf("sonarr import history since: %w", err)
	}
	complete = resp.TotalRecords <= len(resp.Records)
	for _, rec := range resp.Records {
		if !rec.Date.After(since) {
			// The page reached past the window boundary, so the window is
			// fully enumerated even when older records exist beyond the page.
			complete = true
			continue
		}
		inWindow = append(inWindow, rec)
	}
	return inWindow, complete, nil
}

// GetUpgradeDeleteHistorySince returns the episode-file-deleted history
// records dated after since, newest first, from one bounded page (eventType=5
// — episodeFileDeleted). The import-history catch-up pairs these against the
// same window's imports: a delete with data.reason "Upgrade" is the only
// durable proof that an import replaced a file rather than filled a gap.
// Callers must treat an error or incomplete window as "no upgrade proof"
// (announce as new content), never as "no upgrades happened".
func (c *Client) GetUpgradeDeleteHistorySince(since time.Time, pageSize int) (inWindow []HistoryRecord, complete bool, err error) {
	var resp struct {
		TotalRecords int             `json:"totalRecords"`
		Records      []HistoryRecord `json:"records"`
	}
	path := fmt.Sprintf("/api/v3/history?page=1&pageSize=%d&sortKey=date&sortDirection=descending&eventType=5", pageSize)
	if err := c.do("GET", path, nil, &resp); err != nil {
		return nil, false, fmt.Errorf("sonarr upgrade-delete history since: %w", err)
	}
	complete = resp.TotalRecords <= len(resp.Records)
	for _, rec := range resp.Records {
		if !rec.Date.After(since) {
			// The page reached past the window boundary, so the window is
			// fully enumerated even when older records exist beyond the page.
			complete = true
			continue
		}
		inWindow = append(inWindow, rec)
	}
	return inWindow, complete, nil
}

// MarkHistoryFailed marks one grab history record as a failed download — the
// "Mark as Failed" button. It is Sonarr's only route to blocklist a release
// that already finished and imported: the blocklist endpoint has no add
// operation, and the queue-side blocklist flag needs a live queue row, which a
// download that completed two weeks ago no longer has. Marking a grab failed
// also lets Sonarr decide for itself whether to look for a replacement (see
// GetFailedDownloadPolicy).
func (c *Client) MarkHistoryFailed(historyID int64) error {
	path := fmt.Sprintf("/api/v3/history/failed/%d", historyID)
	if err := c.do(http.MethodPost, path, nil, nil); err != nil {
		return fmt.Errorf("sonarr mark history failed: %w", err)
	}
	return nil
}

// GetFailedDownloadPolicy reports the instance's autoRedownloadFailed setting:
// whether Sonarr searches for a replacement on its own once a download is
// marked failed. That is the admin's decision, so a caller that blocklists a
// release must read it rather than assume — with the policy on, adding a search
// of our own only duplicates the grab Sonarr already dispatched.
func (c *Client) GetFailedDownloadPolicy() (autoRedownloadFailed bool, err error) {
	setting, err := c.GetFailedDownloadPolicySetting()
	return setting != nil && *setting, err
}

// GetFailedDownloadPolicySetting preserves missing or null as unknown for action reviews.
func (c *Client) GetFailedDownloadPolicySetting() (*bool, error) {
	var config struct {
		AutoRedownloadFailed *bool `json:"autoRedownloadFailed"`
	}
	if err := c.do("GET", "/api/v3/config/downloadclient", nil, &config); err != nil {
		return nil, fmt.Errorf("sonarr download client config: %w", err)
	}
	return config.AutoRedownloadFailed, nil
}

func (c *Client) GetPostImportCategory(name string) (string, error) {
	var clients []json.RawMessage
	if err := c.do("GET", "/api/v3/downloadclient", nil, &clients); err != nil {
		return "", err
	}
	return arrcommon.PostImportCategory(clients, name)
}

type CalendarItem struct {
	ID            int            `json:"id"`
	SeriesID      int            `json:"seriesId"`
	SeasonNumber  int            `json:"seasonNumber"`
	EpisodeNumber int            `json:"episodeNumber"`
	Title         string         `json:"title"`
	AirDateUtc    *time.Time     `json:"airDateUtc,omitempty"`
	HasFile       bool           `json:"hasFile"`
	Monitored     bool           `json:"monitored"`
	Series        *SeriesContext `json:"series,omitempty"`
}

// GetCalendar returns monitored episodes airing in [start, end].
func (c *Client) GetCalendar(start, end time.Time) ([]CalendarItem, error) {
	path := fmt.Sprintf("/api/v3/calendar?start=%s&end=%s&unmonitored=false&includeSeries=true",
		url.QueryEscape(start.UTC().Format(time.RFC3339)),
		url.QueryEscape(end.UTC().Format(time.RFC3339)))
	var items []CalendarItem
	if err := c.do("GET", path, nil, &items); err != nil {
		return nil, fmt.Errorf("sonarr calendar: %w", err)
	}
	return items, nil
}

type Release struct {
	GUID      string  `json:"guid"`
	IndexerID int     `json:"indexerId"`
	Indexer   string  `json:"indexer"`
	Title     string  `json:"title"`
	Size      int64   `json:"size"`
	Seeders   int     `json:"seeders"`
	Leechers  int     `json:"leechers"`
	Protocol  string  `json:"protocol"`
	AgeHours  float64 `json:"ageHours"`
	Quality   struct {
		Quality struct {
			Name string `json:"name"`
		} `json:"quality"`
	} `json:"quality"`
	Languages []struct {
		Name string `json:"name"`
	} `json:"languages"`
	Rejected   bool     `json:"rejected"`
	Rejections []string `json:"rejections"`
}

// releaseSearchClient allows the much longer round-trips of interactive
// release searches, which query every configured indexer.
func releaseSearchClient() *http.Client {
	return &http.Client{
		Transport:     httpx.Internal(),
		Timeout:       120 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// SearchReleases runs an interactive release search for a season of a series.
func (c *Client) SearchReleases(seriesID, seasonNumber int) ([]Release, error) {
	var releases []Release
	path := fmt.Sprintf("/api/v3/release?seriesId=%d&seasonNumber=%d", seriesID, seasonNumber)
	if err := c.doWith(releaseSearchClient(), "GET", path, nil, &releases); err != nil {
		return nil, fmt.Errorf("sonarr release search: %w", err)
	}
	return releases, nil
}

// SearchEpisodeReleases runs an interactive release search for a single episode.
func (c *Client) SearchEpisodeReleases(episodeID int) ([]Release, error) {
	var releases []Release
	path := fmt.Sprintf("/api/v3/release?episodeId=%d", episodeID)
	if err := c.doWith(releaseSearchClient(), "GET", path, nil, &releases); err != nil {
		return nil, fmt.Errorf("sonarr episode release search: %w", err)
	}
	return releases, nil
}

// GrabRelease tells Sonarr to send a previously searched release to the
// download client.
func (c *Client) GrabRelease(guid string, indexerID int) error {
	body := map[string]any{"guid": guid, "indexerId": indexerID}
	if err := c.do("POST", "/api/v3/release", body, nil); err != nil {
		return fmt.Errorf("sonarr grab release: %w", err)
	}
	return nil
}

// triggerCommand posts a command payload to Sonarr's command endpoint.
func (c *Client) triggerCommand(payload map[string]any) error {
	if err := c.do("POST", "/api/v3/command", payload, nil); err != nil {
		return fmt.Errorf("sonarr command: %w", err)
	}
	return nil
}

// TriggerSeriesSearch starts an automatic search for all monitored episodes of a series.
func (c *Client) TriggerSeriesSearch(seriesID int) error {
	return c.triggerCommand(map[string]any{"name": "SeriesSearch", "seriesId": seriesID})
}

// TriggerSeasonSearch starts an automatic search for a season.
func (c *Client) TriggerSeasonSearch(seriesID, seasonNumber int) error {
	return c.triggerCommand(map[string]any{"name": "SeasonSearch", "seriesId": seriesID, "seasonNumber": seasonNumber})
}

// TriggerEpisodeSearch starts an automatic search for specific episodes.
func (c *Client) TriggerEpisodeSearch(episodeIDs []int) error {
	return c.triggerCommand(map[string]any{"name": "EpisodeSearch", "episodeIds": episodeIDs})
}

// TriggerRefreshSeries refreshes metadata and rescans files for a series.
func (c *Client) TriggerRefreshSeries(seriesID int) error {
	return c.triggerCommand(map[string]any{"name": "RefreshSeries", "seriesId": seriesID})
}

// TriggerRssSync runs an RSS sync across all indexers.
func (c *Client) TriggerRssSync() error {
	return c.triggerCommand(map[string]any{"name": "RssSync"})
}

// libraryFetchClient allows the much longer round-trips of a full-library
// fetch, whose serve time grows with library size (matching the app's 120s
// ceiling for the same endpoint). The normal 30s client fails closed on
// libraries big enough to matter.
func libraryFetchClient() *http.Client {
	return &http.Client{
		Transport:     httpx.Internal(),
		Timeout:       120 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// GetAllSeries lists every series in the Sonarr library.
func (c *Client) GetAllSeries() ([]Series, error) {
	var series []Series
	if err := c.doWith(libraryFetchClient(), "GET", "/api/v3/series", nil, &series); err != nil {
		return nil, fmt.Errorf("sonarr series list: %w", err)
	}
	return series, nil
}

type DiskSpace struct {
	Path       string `json:"path"`
	Label      string `json:"label"`
	FreeSpace  int64  `json:"freeSpace"`
	TotalSpace int64  `json:"totalSpace"`
}

// GetDiskSpace reports disk usage for Sonarr's mounted volumes.
func (c *Client) GetDiskSpace() ([]DiskSpace, error) {
	var disks []DiskSpace
	if err := c.do("GET", "/api/v3/diskspace", nil, &disks); err != nil {
		return nil, fmt.Errorf("sonarr diskspace: %w", err)
	}
	return disks, nil
}

// HealthCheck is one entry from Sonarr's system health report: a config-level
// problem (download client unreachable, remote path mapping, indexers down, no
// root folder, low disk, etc.). Type is one of ok/notice/warning/error.
type HealthCheck struct {
	Source  string `json:"source"`
	Type    string `json:"type"`
	Message string `json:"message"`
	WikiURL string `json:"wikiUrl"`
}

// GetHealth returns Sonarr's current system health checks. These surface
// config-level root causes (download client down, remote path mapping wrong,
// indexers unavailable) that per-item queue diagnosis can only guess at.
func (c *Client) GetHealth() ([]HealthCheck, error) {
	var checks []HealthCheck
	if err := c.do("GET", "/api/v3/health", nil, &checks); err != nil {
		return nil, fmt.Errorf("sonarr health: %w", err)
	}
	return checks, nil
}

type Episode struct {
	ID            int        `json:"id"`
	TVDBID        int        `json:"tvdbId"`
	SeriesID      int        `json:"seriesId"`
	SeasonNumber  int        `json:"seasonNumber"`
	EpisodeNumber int        `json:"episodeNumber"`
	Title         string     `json:"title"`
	AirDateUtc    *time.Time `json:"airDateUtc,omitempty"`
	HasFile       bool       `json:"hasFile"`
	EpisodeFileID int        `json:"episodeFileId"`
	Monitored     bool       `json:"monitored"`
}

// As with embedded queue episodes, JSON omission is not the Specials season.
func (e *Episode) UnmarshalJSON(data []byte) error {
	type episode Episode
	value := episode{SeasonNumber: -1}
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*e = Episode(value)
	return nil
}

// EpisodeFile is Sonarr's metadata for one completed episode file on disk.
// SceneName is the release the file arrived as and DateAdded is when Sonarr
// imported it — together they say which release put this file here and when,
// which is the only way to tell a file apart from the episode it claims to be.
type EpisodeFile struct {
	ID           int        `json:"id"`
	SeriesID     int        `json:"seriesId"`
	SeasonNumber int        `json:"seasonNumber"`
	RelativePath string     `json:"relativePath"`
	Path         string     `json:"path"`
	Size         int64      `json:"size"`
	SceneName    string     `json:"sceneName"`
	DateAdded    *time.Time `json:"dateAdded"`
	Quality      struct {
		Quality struct {
			Name string `json:"name"`
		} `json:"quality"`
	} `json:"quality"`
	// MediaInfo is the arr's ffprobe-derived truth about the file on disk —
	// the only place resolution, codecs, audio languages, and subtitles are
	// knowable without scanning anything ourselves. Pointer-typed: older
	// records may not carry it.
	MediaInfo *FileMediaInfo `json:"mediaInfo"`
}

// FileMediaInfo is the media-property block Sonarr serves on a file record.
type FileMediaInfo struct {
	AudioChannels     float64 `json:"audioChannels"`
	AudioCodec        string  `json:"audioCodec"`
	AudioLanguages    string  `json:"audioLanguages"`
	Height            int     `json:"height"`
	Width             int     `json:"width"`
	Resolution        string  `json:"resolution"`
	RunTime           string  `json:"runTime"`
	VideoCodec        string  `json:"videoCodec"`
	VideoDynamicRange string  `json:"videoDynamicRange"`
	Subtitles         string  `json:"subtitles"`
}

// Measures4K reports whether Sonarr's analysis measured the file at 4K: at
// least 3200 pixels wide or 2100 tall, the line Sonarr itself draws for
// 2160p, so a wide 3840x1600 film counts. The quality name is deliberately not
// consulted: with analysis switched off, Sonarr takes it from the release name
// alone. A file with no measurement never counts.
func (m *FileMediaInfo) Measures4K() bool {
	if m == nil {
		return false
	}
	width, height := m.Width, m.Height
	if width <= 0 || height <= 0 {
		w, h, ok := strings.Cut(strings.TrimSpace(m.Resolution), "x")
		if !ok {
			return false
		}
		width, _ = strconv.Atoi(w)
		height, _ = strconv.Atoi(h)
	}
	if width <= 0 || height <= 0 {
		return false
	}
	return width >= 3200 || height >= 2100
}

// GetEpisodeFile returns live metadata for one completed file in Sonarr.
func (c *Client) GetEpisodeFile(id int) (*EpisodeFile, error) {
	var file EpisodeFile
	path := fmt.Sprintf("/api/v3/episodefile/%d", id)
	if err := c.do(http.MethodGet, path, nil, &file); err != nil {
		return nil, fmt.Errorf("sonarr episode file: %w", err)
	}
	return &file, nil
}

// GetEpisodeFiles lists every file Sonarr holds for a series, across seasons.
// The episode list says only whether a file exists; these records say what it
// actually is (scene name, quality) and when it landed, so a file's import time
// can be compared against the air time of the episode it sits on.
func (c *Client) GetEpisodeFiles(seriesID int) ([]EpisodeFile, error) {
	var files []EpisodeFile
	path := fmt.Sprintf("/api/v3/episodefile?seriesId=%d", seriesID)
	if err := c.do(http.MethodGet, path, nil, &files); err != nil {
		return nil, fmt.Errorf("sonarr episode files: %w", err)
	}
	return files, nil
}

// DeleteEpisodeFile deletes one imported file from disk and from Sonarr's
// records. The episode itself stays monitored, so Sonarr remains free to grab a
// replacement under its own policy.
func (c *Client) DeleteEpisodeFile(id int) error {
	path := fmt.Sprintf("/api/v3/episodefile/%d", id)
	if err := c.do(http.MethodDelete, path, nil, nil); err != nil {
		return fmt.Errorf("sonarr delete episode file: %w", err)
	}
	return nil
}

// GetEpisodes lists the episodes of one season of a series.
func (c *Client) GetEpisodes(seriesID, seasonNumber int) ([]Episode, error) {
	var episodes []Episode
	path := fmt.Sprintf("/api/v3/episode?seriesId=%d&seasonNumber=%d", seriesID, seasonNumber)
	if err := c.do("GET", path, nil, &episodes); err != nil {
		return nil, fmt.Errorf("sonarr episodes: %w", err)
	}
	return episodes, nil
}

// GetAllEpisodes lists every episode of a series across all seasons.
func (c *Client) GetAllEpisodes(seriesID int) ([]Episode, error) {
	var episodes []Episode
	path := fmt.Sprintf("/api/v3/episode?seriesId=%d", seriesID)
	if err := c.do("GET", path, nil, &episodes); err != nil {
		return nil, fmt.Errorf("sonarr episodes: %w", err)
	}
	return episodes, nil
}

// GetAllEpisodesContext reads the native episode identities once for a bounded
// presentation batch. It never scans catalog seasons or searches by title.
func (c *Client) GetAllEpisodesContext(ctx context.Context, seriesID int) ([]Episode, error) {
	resp, err := c.doRequestContext(ctx, http.MethodGet, fmt.Sprintf("/api/v3/episode?seriesId=%d", seriesID))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sonarr episodes: status %d", resp.StatusCode)
	}
	var episodes []Episode
	if err = decodeResponse(resp, &episodes); err != nil {
		return nil, fmt.Errorf("decode sonarr episodes: %w", err)
	}
	return episodes, nil
}

// Completion is an on-disk completeness rollup: how many episodes have files
// versus how many are actually obtainable right now ("aired": released, or
// already on disk). Unaired episodes are excluded on purpose — a fully
// caught-up airing series is complete for availability purposes, while an
// ended series with gaps is not, regardless of what is monitored.
type Completion struct {
	Files int
	Aired int
}

// Complete reports whether every obtainable episode has a file.
func (c Completion) Complete() bool {
	return c.Aired > 0 && c.Files >= c.Aired
}

// SeriesCompletion aggregates an episode list into a series-wide completion
// plus a per-season breakdown. Specials (season 0) are excluded from the
// series-wide rollup but still reported per-season. Prefer this over
// Statistics.PercentOfEpisodes for availability decisions: percentOfEpisodes
// only counts monitored episodes, so a series with two monitored, downloaded
// episodes and everything else unmonitored reads 100%.
func SeriesCompletion(episodes []Episode, now time.Time) (series Completion, bySeason map[int]Completion) {
	bySeason = make(map[int]Completion)
	for _, e := range episodes {
		aired := e.HasFile || (e.AirDateUtc != nil && !e.AirDateUtc.After(now))
		c := bySeason[e.SeasonNumber]
		if aired {
			c.Aired++
		}
		if e.HasFile {
			c.Files++
		}
		bySeason[e.SeasonNumber] = c
		if e.SeasonNumber > 0 {
			if aired {
				series.Aired++
			}
			if e.HasFile {
				series.Files++
			}
		}
	}
	return series, bySeason
}

// EpisodeTotals returns how many episodes are on disk versus every episode
// Sonarr knows about (aired or not, monitored or not) across the series' real
// (non-Specials) seasons, from the season statistics already present on the
// series. Cheaper than SeriesCompletion (no episode fetch) but stricter: a
// caught-up airing series counts as incomplete because unaired episodes are
// included. Falls back to the series-level statistics when Sonarr sent no
// per-season breakdown.
func (s *Series) EpisodeTotals() (files, total int) {
	for _, season := range s.Seasons {
		if season.SeasonNumber <= 0 || season.Statistics == nil {
			continue
		}
		files += season.Statistics.EpisodeFileCount
		t := season.Statistics.TotalEpisodeCount
		if t == 0 {
			t = season.Statistics.EpisodeCount
		}
		total += t
	}
	if files == 0 && total == 0 && s.Statistics != nil {
		files = s.Statistics.EpisodeFileCount
		total = s.Statistics.TotalEpisodeCount
		if total == 0 {
			total = s.Statistics.EpisodeCount
		}
	}
	return files, total
}

// ManualImportRejection is a single reason Sonarr would not auto-import a file,
// plus whether the rejection is permanent (a force import will likely still
// fail) or temporary.
type ManualImportRejection struct {
	Reason string `json:"reason"`
	Type   string `json:"type"`
}

// ManualImportCandidate is a file Sonarr found for a download, as returned by
// GET /manualimport. Quality and Languages are kept as raw JSON so they can be
// round-tripped verbatim back into the ManualImport command (modeling and
// re-serializing them risks losing fields Sonarr requires).
type ManualImportCandidate struct {
	ID           int                     `json:"id"`
	Path         string                  `json:"path"`
	FolderName   string                  `json:"folderName"`
	Name         string                  `json:"name"`
	Size         int64                   `json:"size"`
	SeriesID     int                     `json:"-"`
	SeasonNumber int                     `json:"seasonNumber"`
	Episodes     []EpisodeContext        `json:"episodes"`
	Quality      json.RawMessage         `json:"quality"`
	Languages    json.RawMessage         `json:"languages"`
	ReleaseGroup string                  `json:"releaseGroup"`
	DownloadID   string                  `json:"downloadId"`
	IndexerFlags int                     `json:"indexerFlags"`
	ReleaseType  string                  `json:"releaseType"`
	Rejections   []ManualImportRejection `json:"rejections"`
}

// UnmarshalJSON decodes a manual-import candidate, lifting the nested series id
// (Sonarr nests it under "series": {"id": ...}) into SeriesID.
func (m *ManualImportCandidate) UnmarshalJSON(data []byte) error {
	type alias ManualImportCandidate
	aux := struct {
		*alias
		Series *struct {
			ID int `json:"id"`
		} `json:"series"`
	}{alias: (*alias)(m)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Series != nil {
		m.SeriesID = aux.Series.ID
	}
	return nil
}

// GetManualImportCandidates lists the files Sonarr found for a download,
// including any rejection reasons, without importing existing files.
func (c *Client) GetManualImportCandidates(downloadID string) ([]ManualImportCandidate, error) {
	var candidates []ManualImportCandidate
	path := fmt.Sprintf("/api/v3/manualimport?downloadId=%s&filterExistingFiles=false", url.QueryEscape(downloadID))
	if err := c.do("GET", path, nil, &candidates); err != nil {
		return nil, fmt.Errorf("sonarr manual import candidates: %w", err)
	}
	return candidates, nil
}

// ManualImportFile is one file to import via the ManualImport command. Quality
// and Languages are passed back verbatim from the candidate. EpisodeIDs must be
// non-empty for Sonarr or the file is silently skipped.
type ManualImportFile struct {
	Path         string          `json:"path"`
	FolderName   string          `json:"folderName,omitempty"`
	SeriesID     int             `json:"seriesId"`
	EpisodeIDs   []int           `json:"episodeIds"`
	Quality      json.RawMessage `json:"quality,omitempty"`
	Languages    json.RawMessage `json:"languages,omitempty"`
	ReleaseGroup string          `json:"releaseGroup,omitempty"`
	DownloadID   string          `json:"downloadId,omitempty"`
	IndexerFlags int             `json:"indexerFlags,omitempty"`
	ReleaseType  string          `json:"releaseType,omitempty"`
}

// ExecuteManualImport tells Sonarr to import the given files. importMode must be
// lowercase (move/copy/auto); the PascalCase form is silently ignored by the
// ManualImport command.
func (c *Client) ExecuteManualImport(files []ManualImportFile, importMode string) error {
	payload := map[string]any{
		"name":       "ManualImport",
		"importMode": importMode,
		"files":      files,
	}
	return c.triggerCommand(payload)
}

// ProcessMonitoredDownloads asks Sonarr to run its import pass over the
// download client now (the pass that normally runs on a timer).
func (c *Client) ProcessMonitoredDownloads() error {
	return c.triggerCommand(map[string]any{"name": "ProcessMonitoredDownloads"})
}

// RescanSeries rescans the files on disk for a series.
func (c *Client) RescanSeries(seriesID int) error {
	return c.triggerCommand(map[string]any{"name": "RescanSeries", "seriesId": seriesID})
}

// GetConfigSummary returns a bounded, secret-free summary of one settings
// section. The raw payloads (which carry API keys and passwords in their
// dynamic fields) are summarized HERE and never leave the client.
func (c *Client) GetConfigSummary(section string) ([]arrcommon.ConfigEntry, error) {
	paths := map[string]string{
		arrcommon.ConfigIndexers:           "/api/v3/indexer",
		arrcommon.ConfigDelayProfiles:      "/api/v3/delayprofile",
		arrcommon.ConfigReleaseProfiles:    "/api/v3/releaseprofile",
		arrcommon.ConfigDownloadClients:    "/api/v3/downloadclient",
		arrcommon.ConfigRemotePathMappings: "/api/v3/remotepathmapping",
	}
	path, ok := paths[section]
	if !ok {
		return nil, fmt.Errorf("unknown config section %q", section)
	}
	var raws []json.RawMessage
	if err := c.do("GET", path, nil, &raws); err != nil {
		return nil, fmt.Errorf("read %s: %w", section, err)
	}
	return arrcommon.SummarizeConfigSection(section, raws), nil
}
