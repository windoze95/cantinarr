package discordnotify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/httpx"
)

// WebhookSettings never includes the URL or the signing secret. Webhook URLs
// often carry their own tokens.
type WebhookSettings struct {
	Events              map[string]bool `json:"events"`
	IncludeAutoApproved bool            `json:"include_auto_approved"`
	Enabled             bool            `json:"enabled"`
	HasURL              bool            `json:"has_url"`
	HasSecret           bool            `json:"has_secret"`
	UseProxy            bool            `json:"use_proxy"`
	GroupingMinutes     int             `json:"grouping_minutes"`
	Recent              []Delivery      `json:"recent"`
	Error               string          `json:"error,omitempty"`
}

// WebhookUpdate uses pointers so older clients preserve settings they cannot
// display. A blank URL or secret keeps the saved one.
type WebhookUpdate struct {
	Enabled             bool             `json:"enabled"`
	URL                 string           `json:"url"`
	Secret              string           `json:"signing_secret"`
	UseProxy            *bool            `json:"use_proxy"`
	Events              *map[string]bool `json:"events"`
	IncludeAutoApproved *bool            `json:"include_auto_approved"`
	GroupingMinutes     *int             `json:"grouping_minutes"`
}

func (s *Service) GetWebhook() (WebhookSettings, error) {
	c, err := s.readDestination(s.db, destinationWebhook)
	if err != nil {
		return WebhookSettings{}, err
	}
	out := WebhookSettings{Events: c.Events, IncludeAutoApproved: c.IncludeAutoApproved, Enabled: c.Enabled, HasURL: c.Webhook != "", HasSecret: c.Secret != "",
		UseProxy: c.UseProxy, GroupingMinutes: c.GroupingMinutes}
	out.Recent, out.Error, err = s.deliveries(destinationWebhook)
	return out, err
}

func (s *Service) SaveWebhook(u WebhookUpdate, remove bool) error {
	return s.save(destinationWebhook, remove, func(c *configuration) error { return c.applyWebhook(u, remove) })
}

func (s *Service) TestWebhook(ctx context.Context, u WebhookUpdate) (Delivery, error) {
	return s.test(ctx, destinationWebhook, func(c *configuration) error { return c.applyWebhook(u, false) },
		map[string]any{"type": "notification.test", "data": map[string]any{}})
}

func (c *configuration) applyWebhook(u WebhookUpdate, remove bool) error {
	if err := c.applyEvents(u.Events, u.IncludeAutoApproved, u.GroupingMinutes); err != nil {
		return err
	}
	if u.UseProxy != nil {
		c.UseProxy = *u.UseProxy
	}
	if endpoint := strings.TrimSpace(u.URL); endpoint != "" && !remove {
		c.Webhook = endpoint
	}
	if secret := strings.TrimSpace(u.Secret); secret != "" && !remove {
		c.Secret = secret
	}
	c.Enabled = u.Enabled
	return c.normalize()
}

func normalizeEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || strings.Contains(raw, "#") || len(raw) > 2048 {
		return "", errors.New("enter an http or https webhook URL")
	}
	return raw, nil
}

// signingKey decodes a Standard Webhooks secret: whsec_ and the base64 of 24
// to 64 random bytes.
func signingKey(secret string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(secret, "whsec_")
	key, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil || len(key) < 24 || len(key) > 64 {
		return nil, errors.New("enter a whsec_ signing secret of 24 to 64 bytes")
	}
	return key, nil
}

var bookIDNames = map[string]string{"hc-book": "hardcover_book", "gr-work": "goodreads_work", "ol-work": "openlibrary_work"}

// webhookMessage renders the payload contract documented for receivers.
// Fields are only ever added; one Cantinarr does not hold is omitted.
func webhookMessage(a requestAlert, external string) map[string]any {
	kind := eventKind(a)
	data := map[string]any{"title": a.Title, "media_type": a.MediaType}
	if a.Subject.Library != "" {
		data["library"] = a.Subject.Library
	}
	if len(a.Units) > 0 {
		units := []map[string]string{}
		for _, u := range a.Units {
			unit := map[string]string{"key": u.Key, "label": u.Label}
			if u.Format != "" {
				unit["format"] = u.Format
			}
			units = append(units, unit)
		}
		data["units"] = units
	}
	requesters, requestIDs := a.Requesters, a.RequestIDs
	if kind != RequestAvailable && a.Subject.RequestID > 0 {
		requesters, requestIDs = []string{a.Username}, []int64{a.Subject.RequestID}
	}
	if a.IssueID > 0 {
		data["issue_id"] = a.IssueID
		if a.Username != "" {
			data["reporter"] = a.Username
		}
	} else if len(requestIDs) > 0 {
		names, seen := []string{}, map[string]bool{}
		for _, name := range requesters {
			if name != "" && !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
		data["requesters"], data["request_ids"] = names, requestIDs
	}
	if publicImageURL(a.Subject.PosterURL) {
		data["poster_url"] = a.Subject.PosterURL
	}
	ids := map[string]any{}
	switch a.MediaType {
	case "movie", "tv":
		if a.Subject.TmdbID > 0 {
			ids["tmdb"] = a.Subject.TmdbID
		}
		if a.MediaType == "tv" && a.TvdbID > 0 {
			ids["tvdb"] = a.TvdbID
		}
	case "music":
		if a.Subject.ForeignID != "" {
			ids["musicbrainz_release_group"] = a.Subject.ForeignID
		}
	case "book":
		for _, key := range chaptarr.NativeBookIdentityKeys(a.Subject.ForeignID) {
			kind, id, _ := strings.Cut(key, ":")
			if name := bookIDNames[kind]; name != "" {
				ids[name] = id
			}
		}
	}
	if len(ids) > 0 {
		data["ids"] = ids
	}
	if link := eventLink(a, external); link != "" {
		data["url"] = link
	}
	return map[string]any{"type": strings.Replace(kind, "_", ".", 1), "data": data}
}

// webhookClient uses the class the administrator chose: an admin-typed
// endpoint is internal unless it is declared an internet host.
func webhookClient(useProxy bool) *http.Client {
	var transport http.RoundTripper = httpx.Internal()
	if useProxy {
		transport = httpx.External()
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// sendWebhook delivers one Standard Webhooks message. The id stays the same
// across retries, so a receiver can discard a copy it already processed; the
// timestamp and signature belong to each attempt.
func sendWebhook(ctx context.Context, c configuration, id string, payload map[string]any, now time.Time) sendResult {
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Webhook, bytes.NewReader(body))
	if err != nil {
		return sendResult{Status: "failed", Detail: "The webhook URL could not be used."}
	}
	timestamp := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", timestamp)
	if c.Secret != "" {
		key, err := signingKey(c.Secret)
		if err != nil {
			return sendResult{Status: "failed", Detail: "The webhook signing secret is invalid."}
		}
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + timestamp + "."))
		mac.Write(body)
		req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	}
	resp, err := webhookClient(c.UseProxy).Do(req)
	if err != nil {
		// Never expose err: it carries the URL, which may hold a token.
		return sendResult{Status: "pending", Detail: "The webhook could not be reached. It will be tried again.", RetryAfter: retryDelay("", 0)}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 65536))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return sendResult{Status: "sent", Detail: "Delivered to the webhook."}
	case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return sendResult{Status: "pending", Detail: fmt.Sprintf("The webhook answered HTTP %d. It will be tried again.", resp.StatusCode), RetryAfter: retryDelay(resp.Header.Get("Retry-After"), 0)}
	}
	return sendResult{Status: "failed", Detail: fmt.Sprintf("The webhook refused the message (HTTP %d). Check the URL and the receiver.", resp.StatusCode)}
}
