package request

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/chaptarr"
)

// This projection is read only by the two book presentation surfaces. Neither
// foreign key is canonical; the selected anchors identify two *native groups*.
type copyIdentity struct {
	ID               int    `json:"id"`
	AuthorID         int    `json:"authorId"`
	ForeignBookID    string `json:"foreignBookId"`
	ForeignEditionID string `json:"foreignEditionId"`
	MediaType        string `json:"mediaType"`
	Added            string `json:"added"`
}

type bookPair struct {
	Ebook string `json:"ebook"`
	Audio string `json:"audiobook"`
}

type linkEdit struct {
	bookPair
	Revision *int64         `json:"revision"`
	EbookID  int            `json:"ebook_id"`
	AudioID  int            `json:"audio_id"`
	Copies   []copyIdentity `json:"copies"`
}

type bookLink struct {
	bookPair
	ID     int64               `json:"id"`
	Copies []chaptarr.LinkBook `json:"copies,omitempty"` // absent if suspended (admin only)
	proof  string
}

type linkView struct {
	Revision *int64     `json:"revision,omitempty"`
	Links    []bookLink `json:"links"`
}

type bookLinkScope struct {
	user         int64
	instance     string
	author       int
	foreign      string
	admin        bool // management route, never inferred from the reader's role
	checkSession func() error
}

var errLinkConflict = errors.New("the book selection changed; refresh and review the records")
var errLinkDenied = errors.New("book library is not available")

// Read authorization and the local generation together, including inside the
// mutation transaction. Personal reads always require the explicit grant.
func (q bookLinkScope) revision(db intentReader) (int64, error) {
	var revision int64
	err := db.QueryRow(`SELECT i.book_link_revision FROM service_instances i, users u
		WHERE i.id=? AND i.service_type='chaptarr' AND u.id=? AND
		((? AND u.role='admin') OR (NOT ? AND EXISTS
		 (SELECT 1 FROM user_instance_grants WHERE instance_id=i.id AND user_id=u.id)))`,
		q.instance, q.user, q.admin, q.admin).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errLinkDenied
	}
	return revision, err
}

type linkLibrary struct {
	groups map[string][]chaptarr.LinkBook
	ids    map[int]int
}

func (s *Service) linkLibrary(ctx context.Context, id string) (linkLibrary, error) {
	client, fingerprint, err := s.registry.GetFreshChaptarrClient(id)
	if err != nil {
		return linkLibrary{}, err
	}
	books, err := client.LinkBooks(ctx)
	if err != nil {
		return linkLibrary{}, err
	}
	if _, after, err := s.registry.GetFreshChaptarrClient(id); err != nil || after != fingerprint {
		return linkLibrary{}, errLinkConflict
	}
	lib := linkLibrary{map[string][]chaptarr.LinkBook{}, map[int]int{}}
	for _, b := range books {
		lib.ids[b.ID]++
		lib.groups[b.ForeignBookID] = append(lib.groups[b.ForeignBookID], b)
	}
	return lib, nil
}

// Compare every reviewed copy, not just the two format anchors. If another
// author shares a foreign ID, even the native detail URL would be ambiguous.
func (lib linkLibrary) resolve(author int, pair bookPair) ([]chaptarr.LinkBook, []copyIdentity) {
	var copies []chaptarr.LinkBook
	for _, key := range []string{pair.Ebook, pair.Audio} {
		group := lib.groups[key]
		if key == "" || strings.TrimSpace(key) != key || len(group) == 0 {
			return nil, nil
		}
		for _, b := range group {
			added, err := time.Parse(time.RFC3339Nano, b.Added)
			if err != nil || added.IsZero() || b.ID <= 0 || lib.ids[b.ID] != 1 ||
				b.AuthorID != author || strings.TrimSpace(b.ForeignEditionID) == "" ||
				b.Monitored == nil || b.Statistics.BookFileCount == nil || *b.Statistics.BookFileCount < 0 ||
				(b.MediaType != chaptarr.FormatEbook && b.MediaType != chaptarr.FormatAudiobook) {
				return nil, nil
			}
			copies = append(copies, b)
		}
	}
	sort.Slice(copies, func(i, j int) bool { return copies[i].ID < copies[j].ID })
	proof := make([]copyIdentity, 0, len(copies))
	for _, b := range copies {
		proof = append(proof, copyIdentity{b.ID, b.AuthorID, b.ForeignBookID, b.ForeignEditionID, b.MediaType, b.Added})
	}
	return copies, proof
}

func (s *Service) readBookLinks(ctx context.Context, q bookLinkScope) (linkView, error) {
	out := linkView{Links: []bookLink{}}
	before, err := q.revision(s.db)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, author_id, ebook_key, audio_key, proof FROM book_format_links
		WHERE instance_id=? AND retired_at IS NULL AND (author_id=? OR ? IN (ebook_key,audio_key))
		ORDER BY id`, q.instance, q.author, q.foreign)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	type saved struct {
		bookLink
		author int
	}
	var links []saved
	for rows.Next() {
		var l saved
		if err := rows.Scan(&l.ID, &l.author, &l.Ebook, &l.Audio, &l.proof); err != nil {
			return out, err
		}
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(links) != 0 {
		lib, err := s.linkLibrary(ctx, q.instance)
		if err != nil {
			return out, err
		}
		for _, l := range links {
			copies, proof := lib.resolve(l.author, l.bookPair)
			raw, _ := json.Marshal(proof)
			if proof != nil && string(raw) == l.proof {
				l.Copies = copies
			} else if !q.admin {
				continue
			}
			out.Links = append(out.Links, l.bookLink)
		}
	}
	if q.checkSession != nil {
		if err := q.checkSession(); err != nil {
			return linkView{}, err
		}
	}
	after, err := q.revision(s.db)
	if err != nil {
		return linkView{}, err
	}
	if after != before {
		return linkView{}, errLinkConflict
	}
	if q.admin {
		out.Revision = &after
	}
	return out, nil
}

func (s *Service) changeBookLink(ctx context.Context, q bookLinkScope, edit linkEdit, unlink int64) error {
	if !q.admin {
		return errLinkDenied
	}
	before, err := q.revision(s.db)
	if err != nil {
		return err
	}
	if edit.Revision == nil {
		return errLinkConflict
	}
	var raw []byte
	if unlink == 0 {
		lib, err := s.linkLibrary(ctx, q.instance)
		if err != nil {
			return err
		}
		_, proof := lib.resolve(q.author, edit.bookPair)
		hasAnchor := func(key, format string, id int) bool {
			return slices.ContainsFunc(proof, func(b copyIdentity) bool {
				return b.ID == id && b.ForeignBookID == key && b.MediaType == format
			})
		}
		sort.Slice(edit.Copies, func(i, j int) bool { return edit.Copies[i].ID < edit.Copies[j].ID })
		if edit.Ebook == edit.Audio || !slices.Equal(proof, edit.Copies) ||
			!hasAnchor(edit.Ebook, "ebook", edit.EbookID) || !hasAnchor(edit.Audio, "audiobook", edit.AudioID) {
			return errLinkConflict
		}
		raw, _ = json.Marshal(proof)
	}
	if q.checkSession != nil {
		if err := q.checkSession(); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := q.revision(tx)
	if err != nil {
		return err
	}
	if unlink == 0 {
		var id int64
		err := tx.QueryRow(`SELECT id FROM book_format_links WHERE instance_id=? AND retired_at IS NULL AND
			created_revision=? AND author_id=? AND ebook_key=? AND audio_key=? AND ebook_id=? AND audio_id=? AND proof=?`,
			q.instance, *edit.Revision+1, q.author, edit.Ebook, edit.Audio, edit.EbookID, edit.AudioID, string(raw)).Scan(&id)
		if err == nil {
			return nil // response lost after this exact edit committed
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if current != before || current != *edit.Revision {
		return errLinkConflict
	}
	if unlink != 0 {
		result, err := tx.Exec(`UPDATE book_format_links SET retired_at=CURRENT_TIMESTAMP, retired_by=?
			WHERE id=? AND author_id=? AND instance_id=? AND retired_at IS NULL`, q.user, unlink, q.author, q.instance)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return errLinkConflict
		}
	} else {
		_, err := tx.Exec(`INSERT INTO book_format_links
			(instance_id,author_id,ebook_key,audio_key,ebook_id,audio_id,created_revision,proof,created_by) VALUES(?,?,?,?,?,?,?,?,?)`,
			q.instance, q.author, edit.Ebook, edit.Audio, edit.EbookID, edit.AudioID, current+1, string(raw), q.user)
		if err != nil {
			if strings.Contains(err.Error(), "book already linked") {
				return errLinkConflict
			}
			return err
		}
	}
	if _, err = tx.Exec(`UPDATE service_instances SET book_link_revision=book_link_revision+1 WHERE id=?`, q.instance); err != nil {
		return err
	}
	return tx.Commit()
}

func (h *Handler) AdminBookLinks(w http.ResponseWriter, r *http.Request) {
	author, _ := strconv.Atoi(chi.URLParam(r, "authorID"))
	h.bookLinks(w, r, bookLinkScope{instance: chi.URLParam(r, "instanceID"), author: author, admin: true})
}

func (h *Handler) PersonalBookLinks(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	author, _ := strconv.Atoi(query.Get("author_id"))
	h.bookLinks(w, r, bookLinkScope{instance: query.Get("instance_id"), author: author, foreign: query.Get("foreign_id")})
}

func (h *Handler) bookLinks(w http.ResponseWriter, r *http.Request, q bookLinkScope) {
	w.Header().Set("Cache-Control", "no-store")
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	q.user = claims.UserID
	q.checkSession = func() error {
		p := auth.PermissionMediaRequest
		if q.admin {
			p = auth.PermissionInstancesManage
		}
		if h.linkPermission == nil {
			return errLinkDenied
		}
		err := h.linkPermission(r.Context(), claims.UserID, claims.DeviceID, p)
		if err != nil && !errors.Is(err, auth.ErrAuthUnavailable) {
			return errLinkDenied
		}
		return err
	}
	if q.instance == "" || (q.author > 0) == (q.foreign != "") {
		writeJSON(w, 400, map[string]string{"error": "select one native author or book and its instance"})
		return
	}
	var out linkView
	var err error
	if r.Method == http.MethodGet {
		out, err = h.service.readBookLinks(r.Context(), q)
	} else {
		var edit linkEdit
		var unlink int64
		if r.Method == http.MethodDelete {
			unlink, err = strconv.ParseInt(chi.URLParam(r, "linkID"), 10, 64)
		}
		if err != nil || (r.Method == http.MethodDelete && unlink <= 0) ||
			json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&edit) != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid book link edit"})
			return
		}
		err = h.service.changeBookLink(r.Context(), q, edit, unlink)
	}
	switch {
	case errors.Is(err, errLinkConflict):
		writeJSON(w, 409, map[string]string{"error": err.Error()})
	case errors.Is(err, errLinkDenied):
		writeJSON(w, 403, map[string]string{"error": err.Error()})
	case err != nil:
		writeJSON(w, 503, map[string]string{"error": "could not check this book library; retry shortly"})
	case r.Method == http.MethodGet:
		writeJSON(w, 200, out)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
