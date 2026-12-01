package discordnotify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

func decodeBody(w http.ResponseWriter, r *http.Request, body any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	d.DisallowUnknownFields()
	if err := d.Decode(body); err != nil {
		return err
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return errors.New("unexpected trailing data")
	}
	return nil
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func settingsReadError(w http.ResponseWriter, err error, message string) {
	if errors.Is(err, errUnreadableDestination) {
		reply(w, http.StatusConflict, map[string]string{"code": "destination_unreadable", "error": message})
		return
	}
	reply(w, http.StatusInternalServerError, map[string]string{"error": message})
}

func (s *Service) handleReset(w http.ResponseWriter, r *http.Request, destination string) bool {
	if r.Method != http.MethodDelete || r.URL.Query().Get("reset") != "true" {
		return false
	}
	if err := s.reset(destination); err != nil {
		reply(w, 500, map[string]string{"error": "The destination could not be reset."})
	} else {
		w.WriteHeader(http.StatusNoContent)
	}
	return true
}

// Handler is mounted behind the admin credentials permission in the router.
func (s *Service) Handler(w http.ResponseWriter, r *http.Request) {
	if s.handleReset(w, r, destinationDiscord) {
		return
	}
	if r.Method == http.MethodGet {
		out, err := s.Get()
		if err != nil {
			settingsReadError(w, err, "Discord settings and delivery status could not be read.")
			return
		}
		reply(w, 200, out)
		return
	}
	var body Update
	if r.Method != http.MethodDelete {
		if err := decodeBody(w, r, &body); err != nil {
			reply(w, 400, map[string]string{"error": "Invalid Discord settings."})
			return
		}
	}
	body.Webhook = strings.TrimSpace(body.Webhook)
	if strings.HasSuffix(r.URL.Path, "/test") {
		out, err := s.TestUpdate(r.Context(), body)
		if err != nil {
			reply(w, 400, map[string]string{"error": "The webhook could not be tested. Enter a valid Discord HTTPS webhook URL, or check the saved settings."})
			return
		}
		reply(w, 200, out)
		return
	}
	if err := s.SaveUpdate(body, r.Method == http.MethodDelete); err != nil {
		reply(w, 400, map[string]string{"error": "The Discord settings could not be saved. Check the webhook, numeric Discord IDs, display name, HTTPS avatar URL, and server storage."})
		return
	}
	out, err := s.Get()
	if err != nil {
		reply(w, 500, map[string]string{"error": "Settings saved, but delivery status could not be read."})
		return
	}
	reply(w, 200, out)
}

// TelegramHandler is mounted behind the admin credentials permission.
func (s *Service) TelegramHandler(w http.ResponseWriter, r *http.Request) {
	if s.handleReset(w, r, destinationTelegram) {
		return
	}
	serveDestination(w, r, [4]string{
		"Telegram settings and delivery status could not be read.",
		"Invalid Telegram settings.",
		"The Telegram test could not be sent. Enter the bot token and chat ID, or check the saved settings.",
		"The Telegram settings could not be saved. Check the bot token, chat ID, topic ID, grouping time, and server storage.",
	}, func() (any, error) { return s.GetTelegram() }, s.SaveTelegram, s.TestTelegram)
}

// WebhookHandler is mounted behind the admin credentials permission.
func (s *Service) WebhookHandler(w http.ResponseWriter, r *http.Request) {
	if s.handleReset(w, r, destinationWebhook) {
		return
	}
	serveDestination(w, r, [4]string{
		"Webhook settings and delivery status could not be read.",
		"Invalid webhook settings.",
		"The webhook test could not be sent. Enter an http or https URL, or check the saved settings.",
		"The webhook settings could not be saved. Check the http or https URL, the whsec_ signing secret, grouping time, and server storage.",
	}, func() (any, error) { return s.GetWebhook() }, s.SaveWebhook, s.TestWebhook)
}

// serveDestination answers with fixed sentences only (read, invalid, test,
// save): a validation error could otherwise echo a submitted credential.
func serveDestination[U any](w http.ResponseWriter, r *http.Request, errs [4]string, get func() (any, error), save func(U, bool) error, test func(context.Context, U) (Delivery, error)) {
	if r.Method == http.MethodGet {
		out, err := get()
		if err != nil {
			settingsReadError(w, err, errs[0])
			return
		}
		reply(w, 200, out)
		return
	}
	var body U
	if r.Method != http.MethodDelete {
		if err := decodeBody(w, r, &body); err != nil {
			reply(w, 400, map[string]string{"error": errs[1]})
			return
		}
	}
	if strings.HasSuffix(r.URL.Path, "/test") {
		out, err := test(r.Context(), body)
		if err != nil {
			reply(w, 400, map[string]string{"error": errs[2]})
			return
		}
		reply(w, 200, out)
		return
	}
	if err := save(body, r.Method == http.MethodDelete); err != nil {
		reply(w, 400, map[string]string{"error": errs[3]})
		return
	}
	out, err := get()
	if err != nil {
		reply(w, 500, map[string]string{"error": "Settings saved, but delivery status could not be read."})
		return
	}
	reply(w, 200, out)
}
