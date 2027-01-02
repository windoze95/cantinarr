// Package uptimekuma reads one published Uptime Kuma status page and turns it
// into the small, client-safe summary the app shows to everyone who signs in:
// which services work, which incidents the owner posted, and which maintenance
// is under way. Uptime Kuma keeps doing the checks; Cantinarr stores nothing.
//
// The status page is read rather than the monitors behind it because it is
// where the owner already decided what people may see, and because it is the
// only data Uptime Kuma offers without a sign-in.
package uptimekuma

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/windoze95/cantinarr-server/internal/httpx"
	"github.com/windoze95/cantinarr-server/internal/transporterr"
)

// Service and overall states. Kuma's "pending" (a check that missed but is
// still being retried) reads as StateChecking and never counts as an outage.
const (
	StateUp          = "up"
	StateDown        = "down"
	StatePartial     = "partial"
	StateMaintenance = "maintenance"
	StateChecking    = "checking"
	StateUnknown     = "unknown"
)

const (
	// freshFor is short enough that an outage shows about as fast as Kuma's
	// own page (which caches heartbeats for a minute) and long enough that a
	// household opening the app together costs one read.
	freshFor = 30 * time.Second
	// failedFor holds a failed read back briefly, so an unreachable page
	// neither slows every client nor stays unknown after it returns.
	failedFor = 10 * time.Second

	readTimeout  = 8 * time.Second
	maxBodyBytes = 2 << 20
)

var (
	// ErrAddress marks an address that is not a status page link.
	ErrAddress        = errors.New("enter the full address of a status page, like https://status.example.com/status/home")
	errNotAStatusPage = errors.New("the address did not answer as an Uptime Kuma status page")
)

var slugPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// Service is one check on the page.
type Service struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// Incident is one message pinned to the page. Kuma calls it an incident.
type Incident struct {
	ID        int64      `json:"id"`
	Title     string     `json:"title"`
	Content   string     `json:"content"`
	Style     string     `json:"style"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Maintenance is one maintenance window Kuma lists on the page. EndsAt is
// absent for a window without a planned end.
type Maintenance struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	EndsAt      *time.Time `json:"ends_at,omitempty"`
}

// Summary is what clients receive. It never carries the page's address.
type Summary struct {
	Configured  bool          `json:"configured"`
	State       string        `json:"state"`
	Services    []Service     `json:"services"`
	Incidents   []Incident    `json:"incidents"`
	Maintenance []Maintenance `json:"maintenance"`
}

func emptySummary(configured bool) Summary {
	return Summary{
		Configured:  configured,
		State:       StateUnknown,
		Services:    []Service{},
		Incidents:   []Incident{},
		Maintenance: []Maintenance{},
	}
}

// Handler serves the summary of whichever status page is connected right now.
type Handler struct {
	address    func() (string, error)
	httpClient *http.Client
	now        func() time.Time

	// mu is held across a read, so callers that arrive together share it.
	mu         sync.Mutex
	cachedFor  string
	cached     Summary
	validUntil time.Time
}

// NewHandler builds a handler. address is asked on every request, so a
// changed instance applies at once; empty means none is connected.
func NewHandler(address func() (string, error)) *Handler {
	return &Handler{address: address, now: time.Now, httpClient: newHTTPClient()}
}

// Redirects are refused: the administrator named one page.
func newHTTPClient() *http.Client {
	return &http.Client{
		Transport:     httpx.Internal(),
		Timeout:       readTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// ServeHTTP answers GET /api/server-status for every signed-in account.
func (h *Handler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	summary, err := h.summary()
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"temporarily unavailable, retry shortly"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(summary)
}

// summary returns the current state. An unreadable page is an unknown state,
// never an error: it must not look like an outage of the services themselves.
// The address is asked again after every wait, so a page that was removed or
// replaced meanwhile is neither read nor served.
func (h *Handler) summary() (Summary, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	address, err := h.address()
	if err != nil {
		return Summary{}, err
	}
	if address == "" {
		return emptySummary(false), nil
	}
	if h.cachedFor == address && h.now().Before(h.validUntil) {
		return h.cached, nil
	}
	// The read belongs to everyone waiting for it, so one client leaving
	// must not cut it short and cache a failure for the rest.
	summary, err := read(context.Background(), h.httpClient, address)
	keep := freshFor
	if err != nil {
		summary, keep = emptySummary(true), failedFor
	}
	h.cachedFor, h.cached, h.validUntil = address, summary, h.now().Add(keep)
	current, err := h.address()
	if err != nil {
		return Summary{}, err
	}
	if current != address {
		return emptySummary(current != ""), nil
	}
	return summary, nil
}

// Validate reads the page once, for the instance form's connection test.
func Validate(ctx context.Context, address string) error {
	_, err := read(ctx, newHTTPClient(), address)
	return err
}

func read(ctx context.Context, client *http.Client, address string) (Summary, error) {
	base, slug, err := split(address)
	if err != nil {
		return Summary{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var page kumaPage
	if err := get(ctx, client, base+"/api/status-page/"+slug, &page); err != nil {
		return Summary{}, err
	}
	if page.Config.Slug == "" {
		return Summary{}, errNotAStatusPage
	}
	var beats kumaHeartbeats
	if err := get(ctx, client, base+"/api/status-page/heartbeat/"+slug, &beats); err != nil {
		return Summary{}, err
	}
	return summarize(page, beats), nil
}

func get(ctx context.Context, client *http.Client, target string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ErrAddress
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not read the status page: %s", transporterr.Summarize(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errors.New("no published status page was found at this address")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the status page answered with status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(out); err != nil {
		return errNotAStatusPage
	}
	return nil
}

// ValidateAddress reports whether raw can name a status page.
func ValidateAddress(raw string) error {
	_, _, err := split(raw)
	return err
}

// split turns https://host[/prefix]/status/slug into its base and slug.
func split(raw string) (base, slug string, err error) {
	u, parseErr := url.Parse(strings.TrimSpace(raw))
	if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", "", ErrAddress
	}
	prefix, slug, found := strings.Cut(strings.TrimRight(u.Path, "/")+"/", "/status/")
	slug = strings.TrimSuffix(slug, "/")
	if !found || !slugPattern.MatchString(slug) {
		return "", "", ErrAddress
	}
	return u.Scheme + "://" + u.Host + prefix, slug, nil
}

type kumaPage struct {
	Config struct {
		Slug string `json:"slug"`
	} `json:"config"`
	// Uptime Kuma before 2.1 sends one incident or null; later versions a list.
	Incident  *kumaIncident  `json:"incident"`
	Incidents []kumaIncident `json:"incidents"`
	Groups    []struct {
		Monitors []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"monitorList"`
	} `json:"publicGroupList"`
	Maintenance []struct {
		ID          int64  `json:"id"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Offset      string `json:"timezoneOffset"`
		Slots       []struct {
			End string `json:"endDate"`
		} `json:"timeslotList"`
	} `json:"maintenanceList"`
}

type kumaIncident struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
	Style   string `json:"style"`
	Created string `json:"createdDate"`
	Updated string `json:"lastUpdatedDate"`
}

type kumaHeartbeats struct {
	List map[string][]struct {
		Status int `json:"status"`
	} `json:"heartbeatList"`
}

func summarize(page kumaPage, beats kumaHeartbeats) Summary {
	out := emptySummary(true)
	seen := map[int64]bool{}
	for _, group := range page.Groups {
		for _, monitor := range group.Monitors {
			// One check may sit in several groups; the app shows it once.
			if seen[monitor.ID] {
				continue
			}
			seen[monitor.ID] = true
			state := StateUnknown
			if list := beats.List[fmt.Sprint(monitor.ID)]; len(list) > 0 {
				state = serviceState(list[len(list)-1].Status)
			}
			out.Services = append(out.Services, Service{Name: monitor.Name, State: state})
		}
	}
	incidents := page.Incidents
	if len(incidents) == 0 && page.Incident != nil {
		incidents = []kumaIncident{*page.Incident}
	}
	for _, incident := range incidents {
		out.Incidents = append(out.Incidents, Incident{
			ID: incident.ID, Title: incident.Title, Content: incident.Content, Style: incident.Style,
			// Kuma stores both in UTC without saying so.
			CreatedAt: parseTime(incident.Created, "Z"),
			UpdatedAt: parseTime(incident.Updated, "Z"),
		})
	}
	for _, window := range page.Maintenance {
		item := Maintenance{ID: window.ID, Title: window.Title, Description: window.Description}
		if len(window.Slots) > 0 {
			item.EndsAt = parseTime(window.Slots[0].End, window.Offset)
		}
		out.Maintenance = append(out.Maintenance, item)
	}
	out.State = overallState(out.Services, len(out.Maintenance) > 0)
	return out
}

func serviceState(status int) string {
	switch status {
	case 0:
		return StateDown
	case 1:
		return StateUp
	case 2:
		return StateChecking
	case 3:
		return StateMaintenance
	default:
		return StateUnknown
	}
}

func overallState(services []Service, maintenance bool) string {
	counts := map[string]int{}
	for _, service := range services {
		counts[service.State]++
	}
	switch {
	case counts[StateDown] > 0 && counts[StateDown] == len(services):
		return StateDown
	case counts[StateDown] > 0:
		return StatePartial
	case maintenance || counts[StateMaintenance] > 0:
		return StateMaintenance
	case counts[StateUp]+counts[StateChecking] > 0:
		return StateUp
	default:
		return StateUnknown
	}
}

// parseTime reads Kuma's two spellings: RFC 3339, and a bare local date and
// time whose offset travels separately.
func parseTime(raw, offset string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	for _, candidate := range []struct{ layout, value string }{
		{time.RFC3339, raw},
		{"2006-01-02 15:04:05Z07:00", raw + offset},
		{"2006-01-02 15:04Z07:00", raw + offset},
		{"2006-01-02T15:04Z07:00", raw + offset},
	} {
		if at, err := time.Parse(candidate.layout, candidate.value); err == nil {
			at = at.UTC()
			return &at
		}
	}
	return nil
}
