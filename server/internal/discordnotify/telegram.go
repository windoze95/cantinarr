package discordnotify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const telegramAPI = "https://api.telegram.org"

// Telegram limits message length after parsing HTML, in UTF-16 code units.
// Rendering keeps the markup itself within these limits, which is stricter.
const (
	telegramCaptionLimit = 1024
	telegramTextLimit    = 4096
)

var (
	botToken    = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)
	channelName = regexp.MustCompile(`^@[A-Za-z][A-Za-z0-9_]{4,31}$`)
)

// TelegramSettings never includes the bot token: it is part of every Bot API URL.
type TelegramSettings struct {
	Events              map[string]bool `json:"events"`
	IncludeAutoApproved bool            `json:"include_auto_approved"`
	Enabled             bool            `json:"enabled"`
	HasBotToken         bool            `json:"has_bot_token"`
	ChatID              string          `json:"chat_id"`
	TopicID             string          `json:"topic_id"`
	Silent              bool            `json:"silent"`
	Poster              bool            `json:"poster"`
	GroupingMinutes     int             `json:"grouping_minutes"`
	Recent              []Delivery      `json:"recent"`
	Error               string          `json:"error,omitempty"`
}

// TelegramUpdate uses pointers so older clients preserve settings they cannot
// display. A blank bot token keeps the saved one.
type TelegramUpdate struct {
	Enabled             bool             `json:"enabled"`
	BotToken            string           `json:"bot_token"`
	ChatID              *string          `json:"chat_id"`
	TopicID             *string          `json:"topic_id"`
	Silent              *bool            `json:"silent"`
	Poster              *bool            `json:"poster"`
	Events              *map[string]bool `json:"events"`
	IncludeAutoApproved *bool            `json:"include_auto_approved"`
	GroupingMinutes     *int             `json:"grouping_minutes"`
}

func (s *Service) GetTelegram() (TelegramSettings, error) {
	c, err := s.readDestination(s.db, destinationTelegram)
	if err != nil {
		return TelegramSettings{}, err
	}
	out := TelegramSettings{Events: c.Events, IncludeAutoApproved: c.IncludeAutoApproved, Enabled: c.Enabled, HasBotToken: c.BotToken != "", ChatID: c.ChatID,
		TopicID: c.ThreadID, Silent: c.Silent, Poster: c.EmbedPoster, GroupingMinutes: c.GroupingMinutes}
	out.Recent, out.Error, err = s.deliveries(destinationTelegram)
	return out, err
}

func (s *Service) SaveTelegram(u TelegramUpdate, remove bool) error {
	return s.save(destinationTelegram, remove, func(c *configuration) error { return c.applyTelegram(u, remove) })
}

func (s *Service) TestTelegram(ctx context.Context, u TelegramUpdate) (Delivery, error) {
	return s.test(ctx, destinationTelegram, func(c *configuration) error { return c.applyTelegram(u, false) },
		map[string]any{"text": "Cantinarr test notification. Enabled request and report events will appear here."})
}

func (c *configuration) applyTelegram(u TelegramUpdate, remove bool) error {
	if err := c.applyEvents(u.Events, u.IncludeAutoApproved, u.GroupingMinutes); err != nil {
		return err
	}
	for _, field := range []struct {
		src *string
		dst *string
	}{{u.ChatID, &c.ChatID}, {u.TopicID, &c.ThreadID}} {
		if field.src != nil {
			*field.dst = strings.TrimSpace(*field.src)
		}
	}
	if u.Silent != nil {
		c.Silent = *u.Silent
	}
	if u.Poster != nil {
		c.EmbedPoster = *u.Poster
	}
	if token := strings.TrimSpace(u.BotToken); token != "" && !remove {
		c.BotToken = token
	}
	c.Enabled = u.Enabled
	return c.normalize()
}

// normalizeTelegram accepts a numeric chat ID (groups and channels are
// negative) or a public @channelname, and a positive forum topic ID.
func normalizeTelegram(c *configuration) error {
	if c.BotToken != "" && !botToken.MatchString(c.BotToken) {
		return errors.New("enter the bot token from BotFather")
	}
	if c.ChatID != "" && !channelName.MatchString(c.ChatID) {
		id, err := strconv.ParseInt(c.ChatID, 10, 64)
		if err != nil || id == 0 {
			return errors.New("enter a numeric chat ID or a public @channelname")
		}
		c.ChatID = strconv.FormatInt(id, 10)
	}
	if c.ThreadID != "" {
		id, err := strconv.ParseInt(c.ThreadID, 10, 64)
		if err != nil || id <= 0 {
			return errors.New("enter a numeric topic ID")
		}
		c.ThreadID = strconv.FormatInt(id, 10)
	}
	return nil
}

// telegramMessage describes one post; sendTelegram picks the Bot API method.
func telegramMessage(a requestAlert, external string, c configuration) map[string]any {
	message := map[string]any{"text": telegramHTML(a, external, telegramTextLimit)}
	if c.EmbedPoster && publicImageURL(a.Subject.PosterURL) {
		message["photo"], message["caption"] = a.Subject.PosterURL, telegramHTML(a, external, telegramCaptionLimit)
	}
	return message
}

var telegramEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// telegramHTML carries the Discord embed's information as Telegram HTML.
func telegramHTML(a requestAlert, external string, limit int) string {
	var b strings.Builder
	used := 0
	write := func(open, value, close string, most int) bool {
		value = fitHTML(value, min(most, limit-used-utf16Len(open+close)-1))
		if value == "" {
			return false
		}
		line := open + value + close
		if used > 0 {
			line = "\n" + line
		}
		b.WriteString(line)
		used += utf16Len(line)
		return true
	}
	field := func(name, value string, most int) {
		if value != "" {
			write("<b>"+name+":</b> ", value, "", most)
		}
	}
	write("<b>", eventTitles[eventKind(a)], "</b>", 100)
	if link := eventLink(a, external); link == "" || !write(`<a href="`+telegramEscaper.Replace(link)+`">`, a.Title, "</a>", 300) {
		write("", a.Title, "", 300)
	}
	field("Type", mediaTypeLabels[a.MediaType], 50)
	field("Requester", a.Username, 200)
	field("Library", a.Subject.Library, 200)
	if len(a.Units) > 0 {
		field("Available", unitLabels(a.Units), 1000)
	} else if a.BookFormat != "" {
		field("Format", bookFormatLabels[a.BookFormat], 50)
	}
	if a.Subject.RequestID > 0 && len(a.Parts) <= 1 {
		field("Request", fmt.Sprintf("#%d", a.Subject.RequestID), 30)
	}
	if a.IssueID > 0 {
		field("Report", fmt.Sprintf("#%d", a.IssueID), 30)
	}
	return b.String()
}

// fitHTML escapes value within room UTF-16 units. A long value is cut on a
// character boundary before escaping, so no entity or tag is ever split.
func fitHTML(value string, room int) string {
	value = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value))
	if escaped := telegramEscaper.Replace(value); utf16Len(escaped) <= room {
		return escaped
	}
	var b strings.Builder
	used := 1 // the ellipsis
	for _, r := range value {
		part := telegramEscaper.Replace(string(r))
		if used += utf16Len(part); used > room {
			break
		}
		b.WriteString(part)
	}
	if b.Len() == 0 {
		return ""
	}
	return b.String() + "…"
}

func utf16Len(s string) (n int) {
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// sendTelegram posts one message. A photo Telegram could not use was never
// posted, so the same event is delivered once as text instead.
func sendTelegram(ctx context.Context, client *http.Client, c configuration, message map[string]any) sendResult {
	body := map[string]any{"chat_id": c.ChatID, "parse_mode": "HTML", "disable_notification": c.Silent}
	if id, err := strconv.ParseInt(c.ChatID, 10, 64); err == nil {
		body["chat_id"] = id
	}
	if c.ThreadID != "" {
		topic, _ := strconv.ParseInt(c.ThreadID, 10, 64)
		body["message_thread_id"] = topic
	}
	if photo, _ := message["photo"].(string); photo != "" {
		body["photo"], body["caption"] = photo, message["caption"]
		result, rejected := callTelegram(ctx, client, c.BotToken, "sendPhoto", body)
		if !rejected {
			return result
		}
		delete(body, "photo")
		delete(body, "caption")
	}
	body["text"] = message["text"]
	body["link_preview_options"] = map[string]bool{"is_disabled": true}
	result, _ := callTelegram(ctx, client, c.BotToken, "sendMessage", body)
	return result
}

// callTelegram reports whether Telegram rejected a photo it could not use.
func callTelegram(ctx context.Context, client *http.Client, token, method string, body map[string]any) (sendResult, bool) {
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, telegramAPI+"/bot"+token+"/"+method, bytes.NewReader(data))
	if err != nil {
		return sendResult{Status: "failed", Detail: "The Telegram bot token could not be used."}, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		// Never expose err: net/http errors include the token in the URL path.
		return sendResult{Status: "unconfirmed", Detail: "Delivery unconfirmed. Telegram may have received the message; it will not be sent again automatically."}, false
	}
	defer resp.Body.Close()
	var reply struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Result      struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
		Parameters struct {
			RetryAfter      float64 `json:"retry_after"`
			MigrateToChatID int64   `json:"migrate_to_chat_id"`
		} `json:"parameters"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&reply)
	// Redact before cutting, so no part of the token can survive the cut.
	reason := []rune(strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, redactToken(reply.Description, token))))
	if len(reason) > 200 {
		reason = append(reason[:199], '…')
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return sendResult{Status: "pending", Detail: "Telegram asked us to wait before sending again.", RetryAfter: retryDelay(resp.Header.Get("Retry-After"), reply.Parameters.RetryAfter)}, false
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if reply.OK && reply.Result.MessageID > 0 {
			return sendResult{Status: "sent", Detail: "Delivered to Telegram."}, false
		}
		return sendResult{Status: "unconfirmed", Detail: "Telegram returned no delivery confirmation; the message will not be sent again automatically."}, false
	case resp.StatusCode >= 500:
		return sendResult{Status: "unconfirmed", Detail: "Telegram encountered an error. Delivery is unconfirmed; the message will not be sent again automatically."}, false
	case reply.Parameters.MigrateToChatID != 0:
		return sendResult{Status: "failed", Detail: fmt.Sprintf("Telegram upgraded this group to a supergroup with chat ID %d. Enter the new chat ID and save.", reply.Parameters.MigrateToChatID)}, false
	case method == "sendPhoto" && resp.StatusCode == http.StatusBadRequest && photoRejected(string(reason)):
		return sendResult{}, true
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound:
		return sendResult{Status: "failed", Detail: "Telegram refused the bot token. Check it with BotFather."}, false
	case len(reason) > 0:
		return sendResult{Status: "failed", Detail: fmt.Sprintf("Telegram refused the message (%s). Check the chat ID, topic ID, and the bot's permissions in the chat.", string(reason))}, false
	}
	return sendResult{Status: "failed", Detail: "Telegram refused the message. Check the chat ID, topic ID, and the bot's permissions in the chat."}, false
}

// Telegram fetches photo URLs itself. These replies mean it could not use the
// poster, so nothing was posted.
func photoRejected(description string) bool {
	description = strings.ToLower(description)
	for _, reason := range []string{"wrong file identifier", "failed to get http url content", "wrong type of the web page content", "image_process_failed", "photo_invalid_dimensions"} {
		if strings.Contains(description, reason) {
			return true
		}
	}
	return false
}

// redactToken removes the bot token, and its secret half on its own, from
// text that could reach a receipt.
func redactToken(text, token string) string {
	if token == "" {
		return text
	}
	text = strings.ReplaceAll(text, token, "[bot token]")
	if _, secret, ok := strings.Cut(token, ":"); ok && secret != "" {
		text = strings.ReplaceAll(text, secret, "[bot token]")
	}
	return text
}
