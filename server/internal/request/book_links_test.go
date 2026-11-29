package request

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/secrets"
)

func copyFixture(id int, key, format string) chaptarr.LinkBook {
	monitored, count := id == 40 || id == 203, 0
	b := chaptarr.LinkBook{ID: id, AuthorID: 1, ForeignBookID: key,
		ForeignEditionID: "edition:" + strconv.Itoa(id), MediaType: format,
		Title: "Same omnibus", Added: "2026-11-29T00:27:09Z", Monitored: &monitored}
	b.Statistics.BookFileCount = &count
	return b
}

type linkTest struct {
	s             *Service
	store         *instance.Store
	path          string
	admin, reader bookLinkScope
	books         []chaptarr.LinkBook
	onRead        func()
	fail          bool
	reads         atomic.Int32
}

func (e *linkTest) open(t *testing.T) {
	t.Helper()
	database, err := db.Open(e.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{23}, 32))
	if err != nil {
		t.Fatal(err)
	}
	e.store = instance.NewStore(database, cipher)
	e.s = NewService(database, instance.NewRegistry(e.store), nil, nil)
}

func newLinkTest(t *testing.T, four bool) *linkTest {
	t.Helper()
	e := &linkTest{path: filepath.Join(t.TempDir(), "links.db"), books: []chaptarr.LinkBook{
		copyFixture(40, "gr:34291", "audiobook"), copyFixture(203, "hc:1494006", "ebook"),
	}}
	if four {
		e.books = append(e.books, copyFixture(152, "gr:34291", "ebook"), copyFixture(93, "hc:1494006", "audiobook"))
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/author" {
			w.Write([]byte(`[{"id":1,"authorName":"Fixture author"}]`))
			return
		}
		if r.Method != "GET" || r.URL.Path != "/api/v1/book" {
			t.Errorf("unexpected upstream request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		e.reads.Add(1)
		if e.onRead != nil {
			e.onRead()
		}
		if e.fail {
			w.WriteHeader(503)
			return
		}
		json.NewEncoder(w).Encode(e.books)
	}))
	t.Cleanup(up.Close)
	e.open(t)
	inst := &instance.Instance{ServiceType: "chaptarr", Name: "Fixture", URL: up.URL, APIKey: "fixture"}
	if err := e.store.Create(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.db.Exec(`INSERT INTO users(id,username,password_hash,role) VALUES(100,'admin','','admin'),(101,'reader','','user')`); err != nil {
		t.Fatal(err)
	}
	e.admin = bookLinkScope{user: 100, instance: inst.ID, author: 1, admin: true}
	e.reader = bookLinkScope{user: 101, instance: inst.ID, foreign: "hc:1494006"}
	e.grant(t)
	return e
}

func (e *linkTest) grant(t *testing.T) {
	t.Helper()
	if _, err := e.s.db.Exec(`INSERT INTO user_instance_grants(user_id,instance_id) VALUES(?,?)`, e.reader.user, e.reader.instance); err != nil {
		t.Fatal(err)
	}
}

func (e *linkTest) edit(rev int64) linkEdit {
	edit := linkEdit{bookPair: bookPair{"hc:1494006", "gr:34291"}, Revision: &rev, EbookID: 203, AudioID: 40}
	for _, b := range e.books {
		if b.ForeignBookID != edit.Ebook && b.ForeignBookID != edit.Audio {
			continue
		}
		edit.Copies = append(edit.Copies, copyIdentity{b.ID, b.AuthorID, b.ForeignBookID, b.ForeignEditionID, b.MediaType, b.Added})
	}
	return edit
}

func TestManualBookLinkRestartAndUnlink(t *testing.T) {
	for _, four := range []bool{false, true} {
		t.Run(strconv.FormatBool(four), func(t *testing.T) {
			e := newLinkTest(t, four)
			ctx := context.Background()
			if view, err := e.s.readBookLinks(ctx, e.admin); err != nil || len(view.Links) != 0 || e.reads.Load() != 0 {
				t.Fatalf("unlinked: %+v %v", view, err)
			}
			if _, err := e.s.db.Exec(`INSERT INTO request_log(user_id,tmdb_id,foreign_id,media_type,title,status,book_format,book_record_id,instance_id) VALUES(101,0,'gr:34291','book','Omnibus','denied','audiobook',40,?)`, e.admin.instance); err != nil {
				t.Fatal(err)
			}
			digest, err := e.s.GetBookLibraryDigestForInstance(e.reader.user, e.reader.instance)
			if err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(digest)
			edit := e.edit(0)
			for range 2 {
				if err := e.s.changeBookLink(ctx, e.admin, edit, 0); err != nil {
					t.Fatal(err)
				}
			}
			e.s.db.Close()
			e.open(t)
			view, err := e.s.readBookLinks(ctx, e.reader)
			if err != nil || len(view.Links) != 1 || len(view.Links[0].Copies) != len(e.books) || view.Revision != nil {
				t.Fatalf("reader: %+v %v", view, err)
			}
			other := e.reader
			other.foreign = "unrelated"
			if view, err := e.s.readBookLinks(ctx, other); err != nil || len(view.Links) != 0 {
				t.Fatalf("unrelated: %+v %v", view, err)
			}
			digest, err = e.s.GetBookLibraryDigestForInstance(e.reader.user, e.reader.instance)
			after, _ := json.Marshal(digest)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("association changed ownership digest")
			}
			id := view.Links[0].ID
			if err := e.s.changeBookLink(ctx, e.admin, e.edit(1), id); err != nil {
				t.Fatal(err)
			}
			if err := e.s.changeBookLink(ctx, e.admin, edit, 0); !errors.Is(err, errLinkConflict) {
				t.Fatalf("stale relink %v", err)
			}
			view, err = e.s.readBookLinks(ctx, e.reader)
			if err != nil || len(view.Links) != 0 {
				t.Fatalf("unlink: %+v %v", view, err)
			}
			var n int
			if err := e.s.db.QueryRow(`SELECT count(*) FROM request_log WHERE user_id=101 AND status='denied' AND foreign_id='gr:34291' AND book_format='audiobook' AND book_record_id=40`).Scan(&n); err != nil || n != 1 {
				t.Fatal("lost saved request")
			}
			if err := e.s.db.QueryRow(`SELECT count(*) FROM book_format_links WHERE created_by=100 AND retired_by=100`).Scan(&n); err != nil || n != 1 {
				t.Fatal("missing edit receipt")
			}
		})
	}
}

func TestManualBookLinkRejectsChangedCopies(t *testing.T) {
	for name, mutate := range map[string]func(*linkTest){
		"deletion":             func(e *linkTest) { e.books = e.books[1:] },
		"rekey":                func(e *linkTest) { e.books[0].ForeignBookID = "new" },
		"numeric ID reused":    func(e *linkTest) { e.books[0].Added = "2026-11-29T10:27:09Z" },
		"ambiguous author":     func(e *linkTest) { e.books[1].AuthorID++ },
		"new sibling":          func(e *linkTest) { e.books = append(e.books, copyFixture(80, "gr:34291", "ebook")) },
		"unknown format":       func(e *linkTest) { e.books[0].MediaType = "unknown" },
		"edition unavailable":  func(e *linkTest) { e.books[0].ForeignEditionID = "" },
		"duplicate numeric ID": func(e *linkTest) { e.books = append(e.books, copyFixture(40, "elsewhere", "ebook")) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newLinkTest(t, true)
			ctx := context.Background()
			edit := e.edit(0)
			if err := e.s.changeBookLink(ctx, e.admin, edit, 0); err != nil {
				t.Fatal(err)
			}
			mutate(e)
			if view, err := e.s.readBookLinks(ctx, e.reader); err != nil || len(view.Links) != 0 {
				t.Fatalf("exposed stale link: %+v %v", view, err)
			}
			if err := e.s.changeBookLink(ctx, e.admin, edit, 0); !errors.Is(err, errLinkConflict) {
				t.Fatalf("accepted changed copy: %v", err)
			}
			view, err := e.s.readBookLinks(ctx, e.admin)
			if err != nil || len(view.Links) != 1 || len(view.Links[0].Copies) != 0 {
				t.Fatalf("lost suspended link: %+v %v", view, err)
			}
			if err = e.s.changeBookLink(ctx, e.admin, linkEdit{Revision: view.Revision}, view.Links[0].ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManualBookLinkAuthorizesAfterProviderAndRepoint(t *testing.T) {
	e := newLinkTest(t, false)
	ctx := context.Background()
	if err := e.s.changeBookLink(ctx, e.admin, e.edit(0), 0); err != nil {
		t.Fatal(err)
	}
	e.fail = true
	if view, err := e.s.readBookLinks(ctx, e.reader); err == nil || len(view.Links) != 0 {
		t.Fatal("provider failure presented as absence")
	}
	e.fail = false
	e.onRead = func() {
		if _, err := e.s.db.Exec(`DELETE FROM user_instance_grants WHERE user_id=?`, e.reader.user); err != nil {
			t.Error(err)
		}
	}
	if view, err := e.s.readBookLinks(ctx, e.reader); !errors.Is(err, errLinkDenied) || len(view.Links) != 0 {
		t.Fatalf("revoked reader: %+v %v", view, err)
	}
	e.onRead = nil
	before := e.reads.Load()
	for _, scope := range []bookLinkScope{e.reader, {user: e.admin.user, instance: e.reader.instance, foreign: e.reader.foreign}, {user: e.reader.user, admin: true, instance: e.reader.instance, author: 1}} {
		if _, err := e.s.readBookLinks(ctx, scope); !errors.Is(err, errLinkDenied) {
			t.Fatalf("access allowed: %v", err)
		}
	}
	if e.reads.Load() != before {
		t.Fatal("unauthorized provider read")
	}
	e.onRead = func() {
		_, err := e.s.db.Exec(`UPDATE users SET role='user' WHERE id=100`)
		if err != nil {
			t.Error(err)
		}
	}
	if err := e.s.changeBookLink(ctx, e.admin, e.edit(0), 0); !errors.Is(err, errLinkDenied) {
		t.Fatalf("demoted admin: %v", err)
	}
	e.onRead = nil
	e.grant(t)
	inst, err := e.store.Get(e.reader.instance)
	if err != nil {
		t.Fatal(err)
	}
	url := inst.URL
	inst.URL = "http://unused.invalid"
	if err = e.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	inst.URL = url
	if err = e.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if view, err := e.s.readBookLinks(ctx, e.reader); err != nil || len(view.Links) != 0 {
		t.Fatalf("repoint restored link: %+v %v", view, err)
	}
}

func TestManualBookLinkConcurrentEdits(t *testing.T) {
	e := newLinkTest(t, true)
	e.books = append(e.books, copyFixture(50, "other", "audiobook"))
	ctx := context.Background()
	edit := e.edit(0)
	competing := e.edit(0)
	competing.Audio, competing.AudioID = "other", 50
	competing.Copies = nil
	for _, b := range e.books {
		if b.ForeignBookID != competing.Audio && b.ForeignBookID != competing.Ebook {
			continue
		}
		competing.Copies = append(competing.Copies, copyIdentity{b.ID, b.AuthorID, b.ForeignBookID, b.ForeignEditionID, b.MediaType, b.Added})
	}
	results := make(chan error, 2)
	for _, change := range []linkEdit{edit, competing} {
		go func() { results <- e.s.changeBookLink(ctx, e.admin, change, 0) }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, errLinkConflict) {
		t.Fatalf("competing writes: %v %v", first, second)
	}
	view, err := e.s.readBookLinks(ctx, e.admin)
	if err != nil || len(view.Links) != 1 {
		t.Fatalf("partial link: %+v %v", view, err)
	}
	id := view.Links[0].ID
	for range 2 {
		go func() { results <- e.s.changeBookLink(ctx, e.admin, linkEdit{Revision: view.Revision}, id) }()
	}
	first, second = <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, errLinkConflict) {
		t.Fatalf("competing unlinks: %v %v", first, second)
	}
	if err = e.s.changeBookLink(ctx, e.admin, e.edit(2), 0); err != nil {
		t.Fatal(err)
	}
	if err = e.s.changeBookLink(ctx, e.admin, e.edit(3), id); !errors.Is(err, errLinkConflict) {
		t.Fatalf("stale link ID unlinked replacement: %v", err)
	}
}
