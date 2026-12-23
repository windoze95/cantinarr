package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// All fixture mutations, including timers and simulated imports, stay inside
// the child process. The handlers are exercised without listening on a port.
func TestBookMusicParity(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestBookMusicParityChild$")
	cmd.Env = append(os.Environ(), "CANTINARR_BOOK_MUSIC_PARITY_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}

func TestBookMusicParityChild(t *testing.T) {
	if os.Getenv("CANTINARR_BOOK_MUSIC_PARITY_CHILD") != "1" {
		t.Skip("run by TestBookMusicParity")
	}
	router := buildRouter()
	user := demoTestLogin(t, router, "user")
	admin := demoTestLogin(t, router, "admin")
	kid := demoTestLogin(t, router, "kid")
	call := func(method, path, token string, body any, want int, fields ...string) string {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		res := demoTestRequest(t, router, method, path, token, data)
		text := res.Body.String()
		if res.Code != want {
			t.Fatalf("%s %s: want %d, got %d: %s", method, path, want, res.Code, text)
		}
		for _, field := range fields {
			if !strings.Contains(text, field) {
				t.Fatalf("%s %s: missing %s in %s", method, path, field, text)
			}
		}
		return text
	}
	requestID := func(body string) int64 {
		t.Helper()
		var result struct {
			ID int64 `json:"request_id"`
		}
		if json.Unmarshal([]byte(body), &result) != nil || result.ID <= 0 {
			t.Fatalf("missing request id: %s", body)
		}
		return result.ID
	}
	delivery := func(id int64) string {
		return fmt.Sprintf("/api/requests/delivery-status?request_id=%d", id)
	}
	approve := func(id int64) string { return fmt.Sprintf("/api/admin/requests/%d/approve", id) }
	chap := "/api/instances/" + instChaptarr + "/api/v1"
	lid := "/api/instances/" + instLidarr + "/api/v1"
	narration := "/api/requests/book-narrations"
	choices := narration + "?instance_id=" + instChaptarr + "&foreign_id=hc%3A440001&book_id=2"

	call("GET", "/api/discover/books/trending?instance_id="+instChaptarr, user, nil, 200, `"foreign_id":"hc:440001"`)
	call("GET", chap+"/book/lookup?term=hc%3A440001", user, nil, 200, `"foreignBookId":"hc:440001"`, `"title":"Pride and Prejudice"`)
	call("GET", chap+"/book/lookup?term=Pride%20and%20Prejudice", user, nil, 200, `"foreignBookId":"1885"`)
	call("GET", "/api/requests/book-status?foreign_id=hc%3A440001&instance_id="+instChaptarr, user, nil, 200,
		`"narration_book_id":2`, `"canonical_foreign_id":"1885"`, `"audiobook":"available"`)
	var catalog struct {
		Choices []struct{ Key, Label, Status string }
	}
	if err := json.Unmarshal([]byte(call("GET", choices, user, nil, 200)), &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Choices) != 3 || catalog.Choices[0].Key == catalog.Choices[1].Key ||
		!strings.Contains(catalog.Choices[0].Label, "Mara Vale") || !strings.Contains(catalog.Choices[1].Label, "Elias Rowan") ||
		catalog.Choices[2].Status != "unsupported" || catalog.Choices[2].Key != "" {
		t.Fatalf("unexpected choices: %+v", catalog)
	}
	call("GET", choices, kid, nil, 403)
	exact := demoNarrationInput{Instance: instChaptarr, Work: "hc:440001", BookID: 2, Key: catalog.Choices[0].Key}
	bad := exact
	bad.Key = "garbage"
	call("POST", narration, user, bad, 400)
	bad = exact
	bad.BookID = 7
	call("POST", narration, user, bad, 409)
	call("POST", "/api/requests", user, map[string]any{"media_type": "book", "book_edition": 2001}, 400, "/api/requests/book-narrations")

	bookID := requestID(call("POST", narration, user, exact, 200, `"state":"approval"`, `"format":"audiobook"`, "Mara Vale"))
	if replay := requestID(call("POST", narration, user, exact, 200)); replay != bookID {
		t.Fatalf("selection was saved twice: %d then %d", bookID, replay)
	}
	call("GET", "/api/admin/requests", admin, nil, 200, "Mara Vale")
	titleReceipt := "/api/requests/delivery-status?media_type=book&foreign_id=1885&instance_id=" + instChaptarr
	call("GET", titleReceipt+"&include_live=false", user, nil, 200, `"delivery":[]`, `"has_narration_requests":true`)
	call("GET", narration+"?instance_id="+instChaptarr+"&foreign_id=1885&book_id=0", user, nil, 200, `"status":"unchecked"`, "Mara Vale")
	call("GET", chap+"/book/201", user, nil, 404)
	call("POST", approve(bookID), admin, nil, 200, `"audiobook":"requested"`, "narration_search_accepted")
	call("GET", delivery(bookID), user, nil, 200, `"status":"requested"`)
	call("GET", chap+"/book/201", user, nil, 200, `"anyEditionOk":false`, `"readingFormatId":2`, `"id":2001`, "Mara Vale")
	call("GET", chap+"/book/202", user, nil, 404)
	call("GET", chap+"/bookfile?bookId=201", user, nil, 200, `[]`)
	demoImportNarration(demoNarrationEditions[0])
	call("GET", chap+"/bookfile?bookId=201", user, nil, 200, `"editionId":2001`, "Mara Vale")
	call("GET", chap+"/bookfile?bookId=2", user, nil, 200, `"editionId":1002`)
	call("GET", chap+"/history?bookId=201", admin, nil, 200, `"eventType":"bookImported"`, "Mara Vale")
	call("GET", "/api/requests/book-recent?limit=1&instance_id="+instChaptarr, user, nil, 200, `"book_id":201`, `"edition_id":2001`)
	call("GET", delivery(bookID), user, nil, 200, `"audiobook":"available"`)
	call("GET", delivery(bookID)+"&include_live=false", user, nil, 200, `"audiobook":"requested"`, `"status_known":false`)
	call("GET", "/api/requests", user, nil, 200, "Mara Vale")
	call("GET", "/api/admin/requests/history?media_type=book&q=Mara", admin, nil, 200, "Mara Vale", `"decision":"approved"`)

	exact.Key = catalog.Choices[1].Key
	secondID := requestID(call("POST", narration, user, exact, 200))
	originalURL := instanceByID(instChaptarr).URL
	withInstance(instChaptarr, func(inst *DemoInstance) { inst.URL = "http://fixture-changed" })
	call("POST", narration, user, exact, 409)
	call("POST", approve(secondID), admin, nil, 200, `"state":"attention"`, "narration_changed")
	call("GET", chap+"/book/202", user, nil, 404)
	withInstance(instChaptarr, func(inst *DemoInstance) { inst.URL = originalURL })

	call("GET", delivery(6)+"&include_live=false", user, nil, 200, `"state":"waiting_library"`, `"format":"ebook"`)
	call("GET", delivery(6)+"&include_live=false", admin, nil, 200, `"state":"waiting_library"`, `"status_known":false`)
	grantInstanceToUser(4, instChaptarr)
	call("GET", delivery(6), kid, nil, 403)
	reqMu.Lock()
	for _, row := range reqLog {
		if row.ID == 6 {
			row.Waiters[4] = bookFormatEbook
		}
	}
	reqMu.Unlock()
	call("GET", delivery(6)+"&include_live=false", kid, nil, 200, `"format":"ebook"`, `"can_cancel":false`)
	call("POST", "/api/requests/6/delivery", kid, map[string]any{"action": "cancel"}, 403)
	call("POST", "/api/requests/6/delivery", admin, map[string]any{"action": "cancel"}, 200, `"state":"cancelled"`)
	withUser(4, func(u *DemoUser) { delete(u.InstanceGrants, serviceChaptarr) })
	call("GET", delivery(6), kid, nil, 403)

	series := "/api/requests/book-series-detail?name=Sherlock%20Holmes&instance_id="
	call("GET", series+instChaptarr, user, nil, 200, `"position":"1"`, `"position":"5"`, "The Hound of the Baskervilles")
	registerInstance(&DemoInstance{ID: "chaptarr-empty", ServiceType: serviceChaptarr})
	call("GET", series+"chaptarr-empty", user, nil, 403)
	grantInstanceToUser(2, "chaptarr-empty")
	call("GET", series+"chaptarr-empty", user, nil, 404)
	call("GET", "/api/requests/book-series?instance_id=chaptarr-empty", user, nil, 200, `"series":[]`)
	call("GET", "/api/requests/book-status?foreign_id=1885&instance_id=chaptarr-empty", user, nil, 200, `"status":"unavailable"`)

	call("GET", "/api/requests/book-status?foreign_id=2493&instance_id="+instChaptarr, user, nil, 200, `"audiobook":"unavailable"`, `"ebook":"available"`)
	rqMu.Lock()
	rqDefaults[rqKey{MediaType: mediaTypeBook, BookFormat: bookFormatAudiobook}] = rqRule{WindowDays: 30}
	rqMu.Unlock()
	call("POST", "/api/requests", user, map[string]any{"media_type": "book", "foreign_id": "18490", "instance_id": instChaptarr,
		"title": "Frankenstein", "book_format": "both"}, 200, `"ebook":"available"`, `"audiobook":"pending"`)
	var pending []struct {
		ID         int64
		ForeignID  string `json:"foreign_id"`
		BookFormat string `json:"book_format"`
	}
	if err := json.Unmarshal([]byte(call("GET", "/api/admin/requests", admin, nil, 200)), &pending); err != nil {
		t.Fatal(err)
	}
	var formatID int64
	for _, row := range pending {
		if row.ForeignID == "18490" && row.BookFormat == bookFormatAudiobook {
			formatID = row.ID
		}
	}
	if formatID == 0 {
		t.Fatal("Frankenstein should have one approval for the missing audiobook")
	}
	call("POST", approve(formatID), admin, nil, 200, `"audiobook":"requested"`)
	call("GET", "/api/requests/book-status?foreign_id=18490&instance_id="+instChaptarr, user, nil, 200,
		`"audiobook":"requested"`, `"ebook":"available"`)

	album := lidAlbumFID(16)
	artist := lidArtistFID(7)
	call("GET", "/api/discover/music/artists?query=John%20Oestmann&instance_id="+instLidarr, user, nil, 200, artist)
	call("GET", "/api/media/music/artists/"+artist+"/albums?instance_id="+instLidarr, user, nil, 200, album, `"artwork":"`+album+`"`)
	call("GET", "/api/media/music/"+album+"?instance_id="+instLidarr, kid, nil, 403)
	art := demoTestRequest(t, router, "GET", "/api/discover/music/artwork/"+album+"?instance_id="+instLidarr, user, nil)
	if art.Code != 200 || art.Header().Get("Cache-Control") != "no-store" || art.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("album artwork: %d %v", art.Code, art.Header())
	}
	musicID := requestID(call("POST", "/api/requests", user, map[string]any{"media_type": "music", "foreign_id": album,
		"instance_id": instLidarr, "title": "minimal_worlds"}, 200, `"state":"approval"`, `"can_manage":false`))
	status := "/api/requests/music-status?instance_id=" + instLidarr + "&foreign_id=" + album + "&include_saved=false"
	call("POST", fmt.Sprintf("/api/requests/%d/delivery", musicID), admin, map[string]any{"action": "retry"}, 400)
	call("GET", delivery(musicID)+"&include_live=false", admin, nil, 200, `"state":"approval"`, `"can_manage":false`)
	call("POST", approve(musicID), admin, nil, 200, `"status":"requested"`, `"state":"complete"`)
	call("GET", status, user, nil, 200, `"status":"requested"`)
	lidarrOnAlbumDownloading(album)
	call("GET", status, user, nil, 200, `"status":"downloading"`)
	call("GET", delivery(musicID)+"&include_live=false", user, nil, 200, `"state":"complete"`, `"status":"requested"`)
	musicFinishSimulation(album)
	call("GET", status, user, nil, 200, `"status":"available"`)
	call("GET", "/api/requests/music-recent?instance_id="+instLidarr+"&limit=1", user, nil, 200, album)
	call("GET", lid+"/album/lookup?term=lidarr:"+album, user, nil, 200, album)

	if text := call("GET", "/api/admin/requests", admin, nil, 200); strings.Contains(text, "The Lantern Sessions") {
		t.Fatalf("#14 still needs approval: %s", text)
	}
	call("GET", "/api/admin/requests/waiting", admin, nil, 200, "The Lantern Sessions", "couldn’t match this album")
	call("GET", delivery(14)+"&include_live=false", admin, nil, 200, `"state":"attention"`, `"can_manage":true`)
	call("GET", "/api/requests/music-saved?instance_id="+instLidarr, user, nil, 200, `"request_id":14`, `"state":"attention"`)
	call("GET", "/api/requests/music-status?include_saved=false&foreign_id="+lidAlbumFID(99)+"&instance_id="+instLidarr,
		user, nil, 200, `"status":"unavailable"`)
	call("GET", "/api/media/music/"+lidAlbumFID(99)+"?instance_id="+instLidarr, user, nil, 200, "The Lantern Sessions")
	call("POST", "/api/requests/14/delivery", user, map[string]any{"action": "retry"}, 200, `"state":"complete"`, `"status":"requested"`)
	registerInstance(&DemoInstance{ID: "lidarr-empty", ServiceType: serviceLidarr})
	grantInstanceToUser(2, "lidarr-empty")
	call("GET", "/api/requests/music-artist?foreign_id="+artist+"&instance_id=lidarr-empty", user, nil, 404)
	call("GET", "/api/requests/music-recent?instance_id=lidarr-empty", user, nil, 200, `"items":[]`)
	call("GET", "/api/instances/lidarr-empty/api/v1/album/lookup?term="+album, user, nil, http.StatusOK, `[]`)
}
