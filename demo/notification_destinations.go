package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type admsDestination struct {
	Enabled         bool            `json:"enabled"`
	Events          map[string]bool `json:"events"`
	AutoApproved    bool            `json:"include_auto_approved"`
	GroupingMinutes int             `json:"grouping_minutes"`
	Recent          []any           `json:"recent"`
	HasBotToken     bool            `json:"has_bot_token"`
	ChatID          string          `json:"chat_id"`
	TopicID         string          `json:"topic_id"`
	Silent          bool            `json:"silent"`
	Poster          bool            `json:"poster"`
	HasURL          bool            `json:"has_url"`
	HasSecret       bool            `json:"has_secret"`
	UseProxy        bool            `json:"use_proxy"`
}

type admsDestinationUpdate struct {
	Enabled         bool             `json:"enabled"`
	Events          *map[string]bool `json:"events"`
	AutoApproved    *bool            `json:"include_auto_approved"`
	GroupingMinutes *int             `json:"grouping_minutes"`
	BotToken        string           `json:"bot_token"`
	ChatID          *string          `json:"chat_id"`
	TopicID         *string          `json:"topic_id"`
	Silent          *bool            `json:"silent"`
	Poster          *bool            `json:"poster"`
	URL             string           `json:"url"`
	Secret          string           `json:"signing_secret"`
	UseProxy        *bool            `json:"use_proxy"`
}

var (
	admsTelegram = admsDefaultDestination()
	admsWebhook  = admsDefaultDestination()
	admsBotToken = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)
	admsChannel  = regexp.MustCompile(`^@[A-Za-z][A-Za-z0-9_]{4,31}$`)
)

func admsDefaultDestination() admsDestination {
	return admsDestination{
		Events:          map[string]bool{"request_pending": true, "request_auto_approved": false},
		GroupingMinutes: 1, Recent: []any{},
	}
}

func admsDecode(w http.ResponseWriter, r *http.Request, body any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	decoder.DisallowUnknownFields()
	return decoder.Decode(body) == nil && decoder.Decode(new(any)) == io.EOF
}

func admsValidGrouping(minutes int) bool {
	return slices.Contains([]int{1, 2, 5, 10, 15, 30, 60}, minutes)
}

func admsSimulatedDelivery(w http.ResponseWriter) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "simulated", "detail": "Simulated test only. No notification was delivered.",
		"updated_at": time.Now().Unix(),
	})
}

func admsDestinationHandler(telegram bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		admsMu.Lock()
		defer admsMu.Unlock()
		saved := &admsWebhook
		if telegram {
			saved = &admsTelegram
		}
		switch r.Method {
		case http.MethodDelete:
			if r.URL.Query().Get("reset") == "true" {
				*saved = admsDefaultDestination()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			saved.Enabled, saved.HasBotToken, saved.HasURL, saved.HasSecret = false, false, false, false
		case http.MethodPut, http.MethodPost:
			var body admsDestinationUpdate
			if !admsDecode(w, r, &body) {
				writeErr(w, http.StatusBadRequest, "Invalid notification destination settings.")
				return
			}
			next := *saved
			next.Events = maps.Clone(saved.Events)
			next.Enabled = body.Enabled
			if body.Events != nil {
				next.Events = *body.Events
			} else if body.AutoApproved != nil {
				next.Events["request_auto_approved"] = *body.AutoApproved
			}
			next.AutoApproved = next.Events["request_auto_approved"]
			if body.GroupingMinutes != nil {
				next.GroupingMinutes = *body.GroupingMinutes
			}
			if !admsValidGrouping(next.GroupingMinutes) || !admsValidEvents(next.Events) {
				writeErr(w, http.StatusBadRequest, "Invalid notification events or grouping time.")
				return
			}
			testing := r.Method == http.MethodPost
			if !next.applyDestination(body, telegram, testing) {
				writeErr(w, http.StatusBadRequest, "Check the destination address and required credentials.")
				return
			}
			if testing {
				admsSimulatedDelivery(w)
				return
			}
			*saved = next
		}
		out := map[string]any{
			"enabled": saved.Enabled, "events": saved.Events, "include_auto_approved": saved.AutoApproved,
			"grouping_minutes": saved.GroupingMinutes, "recent": saved.Recent,
		}
		if telegram {
			out["has_bot_token"], out["chat_id"], out["topic_id"] = saved.HasBotToken, saved.ChatID, saved.TopicID
			out["silent"], out["poster"] = saved.Silent, saved.Poster
		} else {
			out["has_url"], out["has_secret"], out["use_proxy"] = saved.HasURL, saved.HasSecret, saved.UseProxy
		}
		writeJSON(w, http.StatusOK, out)
	}
}

func (d *admsDestination) applyDestination(body admsDestinationUpdate, telegram, testing bool) bool {
	if telegram {
		if token := strings.TrimSpace(body.BotToken); token != "" {
			if !admsBotToken.MatchString(token) {
				return false
			}
			d.HasBotToken = true
		}
		if body.ChatID != nil {
			d.ChatID = strings.TrimSpace(*body.ChatID)
		}
		if body.TopicID != nil {
			d.TopicID = strings.TrimSpace(*body.TopicID)
		}
		chat, _ := strconv.ParseInt(d.ChatID, 10, 64)
		topic, _ := strconv.ParseInt(d.TopicID, 10, 64)
		if d.ChatID != "" && chat == 0 && !admsChannel.MatchString(d.ChatID) || d.TopicID != "" && topic <= 0 {
			return false
		}
		if body.Silent != nil {
			d.Silent = *body.Silent
		}
		if body.Poster != nil {
			d.Poster = *body.Poster
		}
		return !(d.Enabled || testing) || d.HasBotToken && d.ChatID != ""
	}
	if raw := strings.TrimSpace(body.URL); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return false
		}
		d.HasURL = true
	}
	if secret := strings.TrimSpace(body.Secret); secret != "" {
		value, prefixed := strings.CutPrefix(secret, "whsec_")
		decoded, err := base64.StdEncoding.DecodeString(value)
		if !prefixed || err != nil || len(decoded) < 24 || len(decoded) > 64 {
			return false
		}
		d.HasSecret = true
	}
	if body.UseProxy != nil {
		d.UseProxy = *body.UseProxy
	}
	return !(d.Enabled || testing) || d.HasURL
}
