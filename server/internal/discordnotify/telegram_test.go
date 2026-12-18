package discordnotify

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/windoze95/cantinarr-server/internal/secrets"
)

type telegramRequest struct {
	method string
	body   map[string]any
}

// telegramCapture fakes the Bot API. Each reply is "status body"; calls past
// the given replies are delivered.
func telegramCapture(s *Service, replies ...string) *[]telegramRequest {
	calls := []telegramRequest{}
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		calls = append(calls, telegramRequest{method: r.URL.Path, body: body})
		reply := `200 {"ok":true,"result":{"message_id":7}}`
		if len(calls) <= len(replies) {
			reply = replies[len(calls)-1]
		}
		code, text, _ := strings.Cut(reply, " ")
		status, _ := strconv.Atoi(code)
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(text))}, nil
	})
	return &calls
}

func telegramReceipt(t *testing.T, s *Service) Delivery {
	t.Helper()
	got, err := s.GetTelegram()
	if err != nil || len(got.Recent) == 0 {
		t.Fatalf("no Telegram receipt: %+v %v", got, err)
	}
	return got.Recent[0]
}

func validHTML(t *testing.T, text string) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader("<m>" + text + "</m>"))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("invalid HTML (%v): %q", err, text)
		}
	}
}

type posterSource struct {
	fakeSource
	poster string
	// covers answers by format: the first announced format that has one.
	covers map[string]string
	asked  [][]Unit
}

func (p *posterSource) DiscordPoster(_ context.Context, _ Subject, units []Unit, _ []int64, bookFormat string) string {
	p.asked = append(p.asked, units)
	if len(units) == 0 && bookFormat != "" && bookFormat != "both" && p.covers != nil {
		return p.covers[bookFormat]
	}
	for _, unit := range units {
		if cover := p.covers[unit.Format]; cover != "" {
			return cover
		}
	}
	return p.poster
}

func TestTelegramRequestPosterFollowsTheVisibleBookFormat(t *testing.T) {
	const audioCover = "https://assets.hardcover.app/audio.jpg"
	for _, tc := range []struct{ name, want string }{{"allowed cover", audioCover}, {"text only", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t)
			book := seed(t, s, "book")
			execSQL(t, s, `INSERT INTO users(id,username,password_hash) VALUES(2,'listener','')`)
			execSQL(t, s, `INSERT INTO book_request_waiters(request_id,user_id,book_format) VALUES(?,2,'audiobook')`, book)
			s.SetSource(&posterSource{
				fakeSource: fakeSource{blocked: map[int64]bool{1: true}},
				poster:     "https://assets.hardcover.app/ebook.jpg",
				covers:     map[string]string{"audiobook": tc.want},
			})
			c := configuration{destination: destinationTelegram}
			c.EmbedPoster = true
			message, err := s.prepareMessage(context.Background(), requestAlert{
				Kind: RequestApproved, Subject: Subject{RequestID: book},
			}, c, "")
			if err != nil {
				t.Fatal(err)
			}
			if text, _ := message["text"].(string); !strings.Contains(text, "Audiobook") || strings.Contains(text, "eBook") {
				t.Fatalf("text = %q, want audiobook only", text)
			}
			if got, _ := message["photo"].(string); got != tc.want {
				t.Fatalf("photo = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTelegramRequestShape(t *testing.T) {
	s := fixture(t)
	chat, topic, silent := testChat, "42", true
	events := map[string]bool{RequestPending: true}
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, TopicID: &topic, Silent: &silent, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
	s.RequestCreated(seed(t, s, "movie"), true)
	calls := telegramCapture(s)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0]
	if got.method != "/bot"+testBotToken+"/sendMessage" || got.body["chat_id"] != float64(-1001234567890) || got.body["message_thread_id"] != float64(42) ||
		got.body["disable_notification"] != true || got.body["parse_mode"] != "HTML" || got.body["link_preview_options"].(map[string]any)["is_disabled"] != true {
		t.Fatalf("request: %s %v", got.method, got.body)
	}
	if text := got.body["text"].(string); !strings.HasPrefix(text, "<b>Request awaiting approval</b>\n") || !strings.Contains(text, `<a href="https://cantinarr.example/#/approvals">A title</a>`) || !strings.Contains(text, "Requester:</b> requester") {
		t.Fatalf("text: %q", text)
	}
	if d := telegramReceipt(t, s); d.Status != "sent" || d.Detail != "Delivered to Telegram." {
		t.Fatalf("receipt: %+v", d)
	}
	// Without a topic the field is absent; a public channel is addressed by name.
	channel, none, loud := "@cantinarr_alerts", "", false
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, ChatID: &channel, TopicID: &none, Silent: &loud}, false); err != nil {
		t.Fatal(err)
	}
	s.RequestCreated(seed(t, s, "tv"), true)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	got = (*calls)[1]
	if _, ok := got.body["message_thread_id"]; ok || got.body["chat_id"] != channel || got.body["disable_notification"] != false {
		t.Fatalf("channel request: %v", got.body)
	}
}

func TestTelegramFirstEnableSendsOnlySelectedAvailability(t *testing.T) {
	s := fixture(t)
	initial, err := s.GetTelegram()
	if err != nil || initial.Enabled || initial.HasBotToken || !initial.Events[RequestPending] {
		t.Fatal("expected an unconfigured chat with the pending category preselected")
	}
	body := `{"enabled":true,"bot_token":"` + testBotToken + `","chat_id":"` + testChat + `","events":{"request_available":true}}`
	w := httptest.NewRecorder()
	s.TelegramHandler(w, httptest.NewRequest("PUT", "/api/admin/telegram-notifications", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("first save: %d", w.Code)
	}
	tv := seed(t, s, "tv")
	pin(t, s, tv)
	s.RequestCreated(tv, true)
	s.RequestCreated(seed(t, s, "movie"), false)
	execSQL(t, s, `INSERT INTO request_dispatch(request_id,state,code,last_attempt_at,attempts) VALUES(?,'attention','retry_limit',100,5)`, tv)
	s.NotifyUser(1, "request_updated", map[string]any{"request_id": tv, "delivery_state": "attention"})
	execSQL(t, s, `INSERT INTO issues(id,title,tmdb_id,media_type,reporter_id,source) VALUES(3,'A report',550,'tv',1,'user')`)
	s.ReportChanged(IssueCreated, 3, 1, 1)
	s.SetSource(&fakeSource{views: map[int64]Availability{tv: {
		Subject: Subject{RequestID: tv, MediaType: "tv", Title: "A show", InstanceID: "sonarr-a"},
		Units:   []Unit{{Key: "episode:1", Label: "S01E01"}},
	}}})
	if err := s.scanAvailability(context.Background()); err != nil {
		t.Fatal(err)
	}
	start := s.now()
	s.now = func() time.Time { return start.Add(time.Minute) }
	calls := telegramCapture(s)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTelegram()
	if err != nil || len(*calls) != 1 || len(got.Recent) != 1 || got.Recent[0].Status != "sent" || got.Recent[0].Event != RequestAvailable {
		t.Fatalf("expected one availability delivery, got %d calls and %v receipts", len(*calls), got.Recent)
	}
	text, _ := (*calls)[0].body["text"].(string)
	if !strings.Contains(text, eventTitles[RequestAvailable]) || !strings.Contains(text, "S01E01") {
		t.Fatal("unexpected Telegram message on first enable")
	}
}

func TestTelegramEscapesHTMLAndStaysWithinLimits(t *testing.T) {
	a := requestAlert{Kind: RequestApproved, Title: `<b>Tom & Jerry</b> "quoted" > 1`, Username: "<i>name</i>", MediaType: "movie", Subject: Subject{RequestID: 9, TmdbID: 550, InstanceID: "radarr&a", Library: "Films & more"}}
	text := telegramHTML(a, "https://cantinarr.example", telegramTextLimit)
	if !strings.Contains(text, "&lt;b&gt;Tom &amp; Jerry&lt;/b&gt; &quot;quoted&quot; &gt; 1") || strings.Contains(text, "<b>Tom") || strings.Contains(text, "<i>name") ||
		!strings.Contains(text, `href="https://cantinarr.example/#/detail/movie/550?instance_id=radarr%26a"`) || !strings.Contains(text, "Library:</b> Films &amp; more") || !strings.Contains(text, "Request:</b> #9") {
		t.Fatalf("escaping: %q", text)
	}
	validHTML(t, text)
	book := telegramHTML(requestAlert{Kind: RequestApproved, Title: "A book", MediaType: "book", Subject: Subject{ForeignID: "hc:1", InstanceID: "books"}}, "https://cantinarr.example", telegramTextLimit)
	if !strings.Contains(book, `/#/detail/book/hc:1?instance_id=books&amp;source=chaptarr">`) {
		t.Fatalf("attribute escaping: %q", book)
	}
	validHTML(t, book)
	long := strings.Repeat("Ça & 漢字 <😀> ", 900)
	units := []Unit{}
	for i := range 400 {
		units = append(units, Unit{Key: fmt.Sprint(i), Label: fmt.Sprintf("S01E%02d 😀&", i)})
	}
	for _, limit := range []int{telegramCaptionLimit, telegramTextLimit} {
		a = requestAlert{Kind: RequestAvailable, Title: long, Username: long, MediaType: "tv", Units: units, Subject: Subject{RequestID: 9, TmdbID: 550, Library: long}}
		got := telegramHTML(a, "https://cantinarr.example/"+strings.Repeat("a", 300), limit)
		if n := len(utf16.Encode([]rune(got))); n > limit || !strings.Contains(got, "…") || !strings.HasPrefix(got, "<b>Request available</b>") {
			t.Fatalf("limit %d: %d units %q", limit, n, got)
		}
		validHTML(t, got)
	}
}

func TestTelegramPostersAndPhotoFallback(t *testing.T) {
	poster := "https://image.tmdb.org/t/p/w500/poster.jpg"
	for _, tc := range []struct {
		name    string
		on      bool
		url     string
		replies []string
		methods []string
	}{
		{"public poster", true, poster, nil, []string{"sendPhoto"}},
		{"poster off", false, poster, nil, []string{"sendMessage"}},
		{"private poster", true, "http://radarr:7878/MediaCover/1/poster.jpg", nil, []string{"sendMessage"}},
		{"missing poster", true, "", nil, []string{"sendMessage"}},
		{"wrong identifier", true, poster, []string{`400 {"ok":false,"error_code":400,"description":"Bad Request: wrong file identifier/HTTP URL specified"}`}, []string{"sendPhoto", "sendMessage"}},
		{"unfetchable", true, poster, []string{`400 {"ok":false,"error_code":400,"description":"Bad Request: failed to get HTTP URL content"}`}, []string{"sendPhoto", "sendMessage"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t)
			chat, events := testChat, map[string]bool{RequestApproved: true}
			if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, Poster: &tc.on, Events: &events}, false); err != nil {
				t.Fatal(err)
			}
			s.SetSource(&posterSource{poster: tc.url})
			id := seed(t, s, "movie")
			execSQL(t, s, `UPDATE request_log SET approved_by=1,instance_id=NULL WHERE id=?`, id)
			s.NotifyUser(1, "request_decision", map[string]any{"request_id": id, "decision": "approved"})
			calls := telegramCapture(s, tc.replies...)
			for range 2 {
				if err := s.deliverOne(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			methods := []string{}
			for _, call := range *calls {
				methods = append(methods, path.Base(call.method))
			}
			if !reflect.DeepEqual(methods, tc.methods) || telegramReceipt(t, s).Status != "sent" {
				t.Fatalf("methods %v receipt %+v", methods, telegramReceipt(t, s))
			}
			first := (*calls)[0].body
			if methods[0] == "sendPhoto" && (first["photo"] != poster || first["parse_mode"] != "HTML" || len(first["caption"].(string)) == 0 || first["text"] != nil) {
				t.Fatalf("photo request: %v", first)
			}
			if last := (*calls)[len(*calls)-1].body; methods[len(methods)-1] == "sendMessage" && (last["photo"] != nil || last["caption"] != nil || !strings.Contains(last["text"].(string), "Request approved")) {
				t.Fatalf("text request: %v", last)
			}
		})
	}
}

// A book's formats can arrive apart. Each post asks for the cover of the
// formats it announces, so a later audiobook is not shown with the ebook's.
func TestTelegramBookPosterFollowsTheAnnouncedFormat(t *testing.T) {
	s := fixture(t)
	chat, on, events := testChat, true, map[string]bool{RequestAvailable: true}
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, Poster: &on, Events: &events}, false); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, `INSERT INTO service_instances(id,service_type,name,url,api_key) VALUES('books','chaptarr','Books','http://chaptarr:8789','')`)
	book := seed(t, s, "book")
	execSQL(t, s, `UPDATE request_log SET tmdb_id=0,foreign_id='hc:4521',instance_id='books' WHERE id=?`, book)
	shelf := Subject{RequestID: book, Title: "A book", MediaType: "book", ForeignID: "hc:4521", InstanceID: "books"}
	ebook := Unit{Key: "ebook", Label: "eBook ready", Format: "ebook", ForeignID: "hc:4521"}
	audiobook := Unit{Key: "audiobook", Label: "Audiobook ready", Format: "audiobook", ForeignID: "hc:4521"}
	covers := map[string]string{"ebook": "https://covers.example.org/ebook.jpg", "audiobook": "https://covers.example.org/audiobook.jpg"}
	f := &posterSource{covers: covers, fakeSource: fakeSource{views: map[int64]Availability{book: {Subject: shelf}}}}
	s.SetSource(f)
	c, _ := s.readDestination(s.db, destinationTelegram)
	calls := telegramCapture(s)
	for i, units := range [][]Unit{{ebook}, {ebook, audiobook}} {
		f.views[book] = Availability{Subject: shelf, Units: units}
		if err := s.recordAvailability(c, book, f.views[book], ""); err != nil {
			t.Fatal(err)
		}
		now := s.now()
		s.now = func() time.Time { return now.Add(61 * time.Second) }
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(*calls) != i+1 {
			t.Fatalf("post %d: %d Telegram calls", i+1, len(*calls))
		}
	}
	if !reflect.DeepEqual(f.asked, [][]Unit{{ebook}, {audiobook}}) {
		t.Fatalf("formats offered for artwork: %+v", f.asked)
	}
	for i, want := range []string{covers["ebook"], covers["audiobook"]} {
		if call := (*calls)[i]; path.Base(call.method) != "sendPhoto" || call.body["photo"] != want {
			t.Fatalf("post %d: %s %v", i+1, call.method, call.body["photo"])
		}
	}
}

func TestTelegramRateLimitCoolsDownTelegramOnly(t *testing.T) {
	s := fixture(t)
	allEvents(t, s)
	enableTelegram(t, s, everyEvent())
	first, second := seed(t, s, "movie"), seed(t, s, "tv")
	s.RequestCreated(first, true)
	s.RequestCreated(second, true)
	discord, telegram := 0, 0
	limited := true
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"id":"1"}`
		code := 200
		if r.URL.Host == "api.telegram.org" {
			telegram++
			body = `{"ok":true,"result":{"message_id":7}}`
			if limited {
				code, body = 429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`
			}
		} else {
			discord++
		}
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	for range 2 {
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := s.readDestination(s.db, destinationTelegram)
	receipts, _ := s.GetTelegram()
	d := receipts.Recent[1] // the first request's post
	if discord != 2 || telegram != 1 || c.NotBefore != s.now().Unix()+7 || d.Status != "pending" || d.NextAttemptAt != c.NotBefore {
		t.Fatalf("cooldown: discord=%d telegram=%d not_before=%d receipt=%+v", discord, telegram, c.NotBefore-s.now().Unix(), d)
	}
	limited = false
	start := s.now()
	s.now = func() time.Time { return start.Add(7 * time.Second) }
	for range 2 {
		if err := s.deliverOne(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := s.GetTelegram()
	if telegram != 3 || got.Recent[0].Status != "sent" || got.Recent[1].Status != "sent" {
		t.Fatalf("recovery: calls=%d %+v", telegram, got.Recent)
	}
}

func TestTelegramRefusalsAreReadableAndFinal(t *testing.T) {
	for _, tc := range []struct{ reply, status, detail string }{
		{`400 {"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, "failed", "chat not found"},
		{`400 {"ok":false,"error_code":400,"description":"Bad Request: message thread not found"}`, "failed", "topic ID"},
		{`403 {"ok":false,"error_code":403,"description":"Forbidden: bot is not a member of the channel chat"}`, "failed", "is not a member"},
		{`401 {"ok":false,"error_code":401,"description":"Unauthorized"}`, "failed", "bot token"},
		{`400 {"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat","parameters":{"migrate_to_chat_id":-1009876543210}}`, "failed", "-1009876543210"},
		{`502 Bad Gateway`, "unconfirmed", "will not be sent again"},
		{`200 {"ok":true,"result":{}}`, "unconfirmed", "no delivery confirmation"},
		{`302 `, "failed", "refused"},
	} {
		t.Run(tc.reply[:3]+tc.detail, func(t *testing.T) {
			s := fixture(t)
			enableTelegram(t, s, map[string]bool{RequestPending: true})
			s.RequestCreated(seed(t, s, "movie"), true)
			calls := telegramCapture(s, tc.reply)
			for range 2 {
				if err := s.deliverOne(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if d := telegramReceipt(t, s); len(*calls) != 1 || d.Status != tc.status || !strings.Contains(d.Detail, tc.detail) {
				t.Fatalf("calls=%d receipt=%+v", len(*calls), d)
			}
		})
	}
}

func TestTelegramValidation(t *testing.T) {
	s := fixture(t)
	chat := testChat
	for _, token := range []string{"", "123456789", "bot:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw", "123456789:short", testBotToken + "/sendMessage", "123456789:AAHdqTcvCH1vGWJ xfSeofSAs0K5PALDsaw"} {
		if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: token, ChatID: &chat}, false); err == nil {
			t.Errorf("accepted token %q", token)
		}
	}
	for _, id := range []string{"0", "-", "chat", "@abc", "@1channel", "@chan-nel", "-100x", "99999999999999999999999", " "} {
		if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &id}, false); err == nil {
			t.Errorf("accepted chat %q", id)
		}
	}
	for _, topic := range []string{"0", "-3", "x", "1.5"} {
		if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: testBotToken, ChatID: &chat, TopicID: &topic}, false); err == nil {
			t.Errorf("accepted topic %q", topic)
		}
	}
	for _, id := range []string{testChat, "123456789", "@cantinarr_alerts", " -1001234567890 "} {
		topic := "7"
		if err := s.SaveTelegram(TelegramUpdate{Enabled: true, BotToken: " " + testBotToken + " ", ChatID: &id, TopicID: &topic}, false); err != nil {
			t.Errorf("rejected chat %q: %v", id, err)
		}
	}
	if got, _ := s.GetTelegram(); got.ChatID != testChat || got.TopicID != "7" || !got.HasBotToken || !got.Enabled || got.GroupingMinutes != 1 {
		t.Fatalf("saved: %+v", got)
	}
	if err := s.SaveTelegram(TelegramUpdate{Enabled: false}, true); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTelegram(); got.HasBotToken || got.Enabled || got.ChatID != testChat {
		t.Fatalf("remove: %+v", got)
	}
	if err := s.SaveTelegram(TelegramUpdate{Enabled: true}, false); err == nil {
		t.Fatal("enabled without a bot token")
	}
}

func TestTelegramNeverRevealsTheBotToken(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	secret := strings.SplitN(testBotToken, ":", 2)[1]
	s := fixture(t)
	enableTelegram(t, s, everyEvent())
	// net/http wraps transport failures in a *url.Error carrying the full URL.
	s.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, &url.Error{Op: "Post", URL: r.URL.String(), Err: errors.New("dial tcp: i/o timeout")}
	})
	s.RequestCreated(seed(t, s, "movie"), true)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := telegramReceipt(t, s); d.Status != "unconfirmed" {
		t.Fatalf("transport failure: %+v", d)
	}
	d, err := s.TestTelegram(context.Background(), TelegramUpdate{})
	if err != nil || d.Status != "unconfirmed" {
		t.Fatalf("test: %+v %v", d, err)
	}
	// A description that echoes the token is redacted before it is stored.
	s.RequestCreated(seed(t, s, "tv"), true)
	telegramCapture(s, `400 {"ok":false,"error_code":400,"description":"Bad Request: bot`+testBotToken+` (`+secret+`) cannot post"}`)
	if err := s.deliverOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	if d := telegramReceipt(t, s); d.Status != "failed" || !strings.Contains(d.Detail, "cannot post") {
		t.Fatalf("refusal: %+v", d)
	}
	var stored string
	s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, settingsKeys[destinationTelegram]).Scan(&stored)
	if !secrets.IsEncrypted(stored) {
		t.Fatal("plaintext Telegram settings stored")
	}
	seen := []string{stored, logs.String(), d.Detail}
	for _, method := range []string{"GET", "PUT", "POST", "DELETE"} {
		w := httptest.NewRecorder()
		target := "/api/admin/telegram-notifications"
		if method == "POST" {
			target += "/test"
		}
		s.TelegramHandler(w, httptest.NewRequest(method, target, strings.NewReader(`{"enabled":true}`)))
		seen = append(seen, w.Body.String())
	}
	for _, body := range []string{`{"bot_token":"` + testBotToken + `","oops":1}`, `{"bot_token":"` + testBotToken + `/x"}`, `{"bot_token":"` + testBotToken + `","chat_id":"x"}`} {
		w := httptest.NewRecorder()
		s.TelegramHandler(w, httptest.NewRequest("PUT", "/api/admin/telegram-notifications", strings.NewReader(body)))
		if w.Code != 400 {
			t.Fatalf("bad body accepted: %d", w.Code)
		}
		seen = append(seen, w.Body.String())
	}
	rows, _ := s.db.Query(`SELECT detail FROM channel_notifications WHERE destination='telegram'`)
	for rows.Next() {
		var detail string
		rows.Scan(&detail)
		seen = append(seen, detail)
	}
	rows.Close()
	for _, text := range seen {
		if strings.Contains(text, secret) {
			t.Fatalf("token revealed: %q", text)
		}
	}
}

func TestTelegramTestUsesEnteredValuesWithoutSaving(t *testing.T) {
	s := fixture(t)
	calls := telegramCapture(s)
	chat := "@cantinarr_alerts"
	d, err := s.TestTelegram(context.Background(), TelegramUpdate{BotToken: testBotToken, ChatID: &chat})
	if err != nil || d.Status != "sent" || len(*calls) != 1 || (*calls)[0].body["chat_id"] != chat || !strings.Contains((*calls)[0].body["text"].(string), "test notification") {
		t.Fatalf("draft test: %+v %v %v", d, err, *calls)
	}
	if got, _ := s.GetTelegram(); got.HasBotToken || got.ChatID != "" {
		t.Fatal("a draft test saved settings")
	}
	if _, err = s.TestTelegram(context.Background(), TelegramUpdate{ChatID: &chat}); err == nil {
		t.Fatal("tested without a bot token")
	}
}
