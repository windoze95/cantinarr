package request

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/instance"
)

var errNarrationChanged = errors.New("This recording or library changed. Refresh the narrations and choose again.")
var errNarrationUnsupported = errors.New("This library cannot request this recording separately. You can still request any audiobook.")

// A foreign edition is interpreted only in an edition resource on an audio
// book. An ISBN, narrator name or work ID alone cannot identify the clone.
var nativeAudioEdition = regexp.MustCompile(`^(hc:edition:[1-9][0-9]*|gr:[1-9][0-9]*|ol:OL[1-9][0-9]*M|az:[A-Z0-9]{10})(-audiobook)?$`)

type narrationChoice struct {
	Key            string         `json:"key,omitempty"`
	Label          string         `json:"label"`
	Status         string         `json:"status"`
	Receipt        *DeliveryState `json:"receipt,omitempty"`
	BookID         int            `json:"-"`
	EditionID      int            `json:"-"`
	AuthorID       int            `json:"-"`
	ForeignEdition string         `json:"-"`
	targetID       int
	revision       instance.ArrSettingsFingerprint
}

type narrationLibrary struct {
	client   *chaptarr.Client
	revision instance.ArrSettingsFingerprint
	recheck  func() error
}

func (s *Service) narrationLibrary(ctx context.Context, userID int64, instanceID string) (*narrationLibrary, error) {
	if instanceID == "" || s.registry == nil {
		return nil, ErrChaptarrInstanceForbidden
	}
	check := func() error {
		var granted bool
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM user_instance_grants WHERE user_id=? AND instance_id=?)`, userID, instanceID).Scan(&granted)
		if err != nil {
			return err
		}
		if !granted {
			return ErrChaptarrInstanceForbidden
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, err
	}
	c, rev, err := s.registry.GetFreshChaptarrClient(instanceID)
	if err != nil {
		return nil, ErrChaptarrInstanceInvalid
	}
	return &narrationLibrary{c.WithContext(ctx), rev, func() error {
		if err := check(); err != nil {
			return err
		}
		_, now, err := s.registry.GetFreshChaptarrClient(instanceID)
		if err != nil || rev != now {
			return errNarrationChanged
		}
		return nil
	}}, nil
}

func narrationLabel(e chaptarr.NarrationEdition) string {
	parts := []string{strings.Join(e.NarratorNames, ", ")}
	if parts[0] == "" {
		parts[0] = "Narrator not listed"
	}
	if e.Publisher != "" {
		parts = append(parts, e.Publisher)
	}
	if isbn := chaptarr.NormalizeISBN(e.ISBN13); isbn != "" {
		parts = append(parts, isbn)
	}
	return strings.Join(parts, " · ")
}

func (l *narrationLibrary) choice(b *chaptarr.NarrationBook, e chaptarr.NarrationEdition) narrationChoice {
	n := narrationChoice{Label: narrationLabel(e), Status: "unsupported", BookID: b.ID, EditionID: e.ID, AuthorID: b.AuthorID, ForeignEdition: e.ForeignEditionID, revision: l.revision}
	if e.ID <= 0 || e.BookID != b.ID || e.ReadingFormatID != 2 || !nativeAudioEdition.MatchString(e.ForeignEditionID) {
		return n
	}
	// A source catalog must contain exactly one matching durable edition.
	// Its row can be renumbered during a refresh; its label is presentation.
	data, _ := json.Marshal([]any{l.revision, b.ForeignBookID, b.AuthorID, b.ID, e.ForeignEditionID})
	n.Key = fmt.Sprintf("%x", sha256.Sum256(data))
	n.Status = "requestable"
	return n
}

func (l *narrationLibrary) book(ctx context.Context, id int, work string) (*chaptarr.NarrationBook, []chaptarr.NarrationEdition, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	b, err := l.client.NarrationBook(id)
	if err != nil {
		return nil, nil, err
	}
	if b.ID != id || id <= 0 || b.AuthorID <= 0 || b.MediaType != BookFormatAudiobook || b.ForeignBookID != work {
		return nil, nil, errNarrationChanged
	}
	eds, err := l.client.NarrationEditions(id)
	return b, eds, err
}

// Inspect the returned COPY, whose edition row IDs differ from the source.
// Files on other editions of that very same record do not count.
func (l *narrationLibrary) target(ctx context.Context, work string, id int, n narrationChoice) (string, error) {
	b, eds, err := l.book(ctx, id, work)
	if err != nil {
		return "", err
	}
	if b.AuthorID != n.AuthorID {
		return "", errNarrationChanged
	}
	var selected, count int
	var match *chaptarr.NarrationEdition
	for i, e := range eds {
		if e.Monitored {
			selected++
		}
		if e.BookID == id && e.ReadingFormatID == 2 && e.ForeignEditionID == n.ForeignEdition {
			count++
			match = &eds[i]
		}
	}
	if count != 1 || match.ID <= 0 {
		return "", errNarrationChanged
	}
	files, err := l.client.NarrationFiles(id, b.AuthorID)
	if err != nil {
		return "", err
	}
	for _, edition := range files {
		if edition == match.ID {
			return StatusAvailable, nil
		}
	}
	if len(files) != 0 {
		// Searching this copy could replace a different or unidentified file.
		return "unsupported", nil
	}
	if b.Monitored && b.AcceptsAny != nil && !*b.AcceptsAny && selected == 1 && match.Monitored && match.ManualAdd {
		return StatusRequested, nil
	}
	return "unsupported", nil
}

type narrationCatalog struct {
	Choices []narrationChoice `json:"choices"`
	Title   string            `json:"-"`
}

func (l *narrationLibrary) catalog(ctx context.Context, work string, source int) (narrationCatalog, error) {
	out := narrationCatalog{Choices: []narrationChoice{}}
	supported, err := l.client.SupportsWantedNarrations()
	if err != nil {
		return out, err
	}
	if !supported {
		return out, errNarrationUnsupported
	}
	b, eds, err := l.book(ctx, source, work)
	if err != nil {
		return out, err
	}
	out.Title = b.Title
	counts := map[string]int{}
	labels := map[string]int{}
	for _, e := range eds {
		if e.ReadingFormatID == 2 {
			counts[e.ForeignEditionID]++
			labels[narrationLabel(e)]++
		}
	}
	for _, e := range eds {
		if e.ReadingFormatID != 2 {
			continue
		}
		n := l.choice(b, e)
		if counts[e.ForeignEditionID] != 1 || labels[n.Label] != 1 {
			n.Key = ""
			n.Status = "unsupported"
		}
		if n.Key != "" && e.ExistingCopyID > 0 {
			n.targetID = e.ExistingCopyID
			n.Status, err = l.target(ctx, work, e.ExistingCopyID, n)
			if errors.Is(err, errNarrationChanged) {
				n.Status = "unsupported"
			} else if err != nil {
				return out, err
			}
		}
		out.Choices = append(out.Choices, n)
	}
	return out, l.recheck()
}

type narrationInput struct {
	Instance string `json:"instance_id"`
	Work     string `json:"foreign_id"`
	Book     int    `json:"book_id"`
	Key      string `json:"key"`
}

func (h *Handler) Narrations(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	q := r.URL.Query()
	in := narrationInput{Instance: q.Get("instance_id"), Work: q.Get("foreign_id")}
	in.Book, _ = strconv.Atoi(q.Get("book_id"))
	if r.Method == http.MethodPost {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		in = narrationInput{}
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || len(in.Key) != 64 {
			writeJSON(w, 400, map[string]string{"error": "Choose a recording from this library."})
			return
		}
	}
	if (in.Book <= 0 && r.Method == http.MethodPost) || in.Work == "" || in.Instance == "" {
		writeJSON(w, 400, map[string]string{"error": "Select a book in an assigned library."})
		return
	}
	ctx := r.Context()
	l, err := h.service.narrationLibrary(ctx, claims.UserID, in.Instance)
	var result any
	if err == nil {
		catalog := narrationCatalog{Choices: []narrationChoice{}}
		var catalogErr error
		if in.Book > 0 {
			catalog, catalogErr = l.catalog(ctx, in.Work, in.Book)
		}
		if catalogErr != nil {
			catalog.Choices = nil
		}
		err = h.service.narrationReceipts(claims.UserID, in, &catalog)
		if err == nil && catalogErr != nil && (r.Method == http.MethodPost || len(catalog.Choices) == 0) {
			err = catalogErr
		}
		if err == nil && r.Method == http.MethodPost {
			result, err = h.service.saveNarration(claims.UserID, in, catalog)
		} else {
			result = catalog
		}
		if err == nil {
			err = l.recheck()
		}
	}
	if err != nil {
		if writeQuotaError(w, err) {
			return
		}
		code, message := http.StatusBadGateway, "Could not check this library's narrations. Try again."
		switch {
		case errors.Is(err, errNarrationChanged), errors.Is(err, errNarrationUnsupported):
			code, message = 409, err.Error()
		case errors.Is(err, ErrChaptarrInstanceForbidden), errors.Is(err, ErrChaptarrInstanceInvalid):
			code, message = 403, "You no longer have access to this library."
		}
		writeJSON(w, code, map[string]string{"error": message})
		return
	}
	writeJSON(w, 200, result)
}

func (s *Service) narrationReceipts(uid int64, in narrationInput, c *narrationCatalog) error {
	rows, err := s.db.Query(`SELECT MAX(r.id),n.choice_key,n.label FROM request_narrations n JOIN request_log r ON r.id=n.request_id WHERE r.user_id=? AND r.instance_id=? AND r.foreign_id=? GROUP BY n.choice_key ORDER BY MAX(r.id) DESC`, uid, in.Instance, in.Work)
	if err != nil {
		return err
	}
	type saved struct {
		id         int64
		key, label string
	}
	var receipts []saved
	for rows.Next() {
		var r saved
		if err := rows.Scan(&r.id, &r.key, &r.label); err != nil {
			rows.Close()
			return err
		}
		receipts = append(receipts, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, r := range receipts {
		res, err := s.deliveryResponse(uid, []int64{r.id}, c.Title, in.Instance, nil)
		if err != nil {
			return err
		}
		if len(res.Delivery) != 1 {
			continue
		}
		idx := slices.IndexFunc(c.Choices, func(n narrationChoice) bool {
			return n.Key != "" && n.Key == r.key
		})
		if idx >= 0 {
			c.Choices[idx].Receipt = &res.Delivery[0]
		} else {
			c.Choices = append(c.Choices, narrationChoice{Label: r.label, Status: "unchecked", Receipt: &res.Delivery[0]})
		}
	}
	return nil
}

func (s *Service) saveNarration(uid int64, in narrationInput, catalog narrationCatalog) (*CreateResponse, error) {
	for _, n := range catalog.Choices {
		if n.Key != in.Key || n.Key == "" {
			continue
		}
		if n.Receipt != nil && n.Receipt.State != "cancelled" && (n.Receipt.State != "complete" || n.Status != "requestable") {
			return s.DeliveryByID(uid, n.Receipt.RequestID, false)
		}
		if n.Status != "requestable" && n.Status != StatusRequested {
			return nil, errNarrationChanged
		}
		req := &CreateRequest{MediaType: "book", BookFormat: BookFormatAudiobook, Title: catalog.Title + " · " + n.Label, ForeignID: in.Work, InstanceID: in.Instance, narration: &n}
		return s.CreateMediaRequest(uid, req)
	}
	return nil, errNarrationChanged
}

func (s *Service) loadNarration(id int64) (*narrationChoice, error) {
	var n narrationChoice
	var rev []byte
	err := s.db.QueryRow(`SELECT choice_key,source_book,source_edition,author_id,foreign_edition,label,library_revision FROM request_narrations WHERE request_id=?`, id).Scan(&n.Key, &n.BookID, &n.EditionID, &n.AuthorID, &n.ForeignEdition, &n.Label, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(rev) != len(n.revision) {
		return nil, errNarrationChanged
	}
	copy(n.revision[:], rev)
	return &n, nil
}

func (s *Service) liveNarration(ctx context.Context, userID, id int64, inst, work string, n narrationChoice) (string, error) {
	l, err := s.narrationLibrary(ctx, userID, inst)
	if err != nil {
		return "", err
	}
	if l.revision != n.revision {
		return "", errNarrationChanged
	}
	var target int
	if err = s.db.QueryRow(`SELECT book_record_id FROM request_dispatch WHERE request_id=? AND format='audiobook'`, id).Scan(&target); err != nil {
		return "", err
	}
	if target <= 0 {
		return "", errNarrationChanged
	}
	status, err := l.target(ctx, work, target, n)
	if err != nil {
		return "", err
	}
	if status == "unsupported" {
		return "", errNarrationChanged
	}
	return status, l.recheck()
}

func (s *Service) dispatchNarration(ctx context.Context, id int64, token string, r *resolvedRequest) {
	const format = BookFormatAudiobook
	target, code, err := s.deliverNarration(ctx, id, token, r)
	if err != nil {
		state, failure := "retry", "narration_unavailable"
		if errors.Is(err, errNarrationChanged) || errors.Is(err, errNarrationUnsupported) {
			state, failure = "attention", "narration_changed"
		}
		if errors.Is(err, ErrChaptarrInstanceForbidden) || errors.Is(err, ErrChaptarrInstanceInvalid) {
			state, failure = "attention", "access_unavailable"
		}
		if errors.Is(err, errNarrationSearchUncertain) {
			state, failure = "attention", "narration_search_uncertain"
		}
		s.finishDelivery(id, format, token, state, failure, err)
		return
	}
	if _, err = s.db.Exec(`UPDATE request_dispatch SET canonical_foreign_id=?,book_record_id=? WHERE request_id=? AND format=? AND lease_token=?`, r.foreignID, target, id, format, token); err != nil {
		return
	}
	s.finishDelivery(id, format, token, "complete", code, nil)
}

func (s *Service) deliverNarration(ctx context.Context, id int64, token string, r *resolvedRequest) (int, string, error) {
	n := r.narration
	l, err := s.narrationLibrary(ctx, r.userID, r.instanceID)
	if err != nil {
		return 0, "", err
	}
	if l.revision != n.revision {
		return 0, "", errNarrationChanged
	}
	catalog, err := l.catalog(ctx, r.foreignID, n.BookID)
	if err != nil {
		return 0, "", err
	}
	idx := slices.IndexFunc(catalog.Choices, func(c narrationChoice) bool { return c.Key == n.Key })
	if idx < 0 || catalog.Choices[idx].Status == "unsupported" {
		return 0, "", errNarrationChanged
	}
	choice := catalog.Choices[idx]
	l.client = l.client.WithMutationGuard(func() error {
		if err := l.recheck(); err != nil {
			return err
		}
		return s.startDelivery(ctx, id, BookFormatAudiobook, token)
	})
	target := choice.targetID
	if target == 0 {
		var started int64
		if err := s.db.QueryRow(`SELECT delivery_started_at FROM request_dispatch WHERE request_id=? AND format='audiobook' AND lease_token=?`, id, token).Scan(&started); err != nil {
			return 0, "", err
		}
		if started != 0 {
			return 0, "", errNarrationChanged
		}
		target, err = l.client.AddWantedNarration(choice.BookID, choice.EditionID)
		if err != nil {
			return 0, "", err
		}
	}
	status, err := l.target(ctx, r.foreignID, target, choice)
	if err != nil {
		return 0, "", err
	}
	var code string
	switch status {
	case StatusRequested:
		if err := s.searchNarration(ctx, l, r, id, target, token); err != nil {
			return 0, "", err
		}
		code = "narration_search_accepted"
	case StatusAvailable:
		// The file is already there. Saved receipts never freeze availability.
		code = "narration_file_verified"
	default:
		return 0, "", errNarrationChanged
	}
	return target, code, l.recheck()
}

var errNarrationSearchUncertain = errors.New("recording search unconfirmed")

// claimDelivery holds the instance lease. Mark the one targeted write on disk
// before sending it. A new reader or a restarted worker can use its receipt;
// absence from Chaptarr's transient command list is never permission to replay.
func (s *Service) searchNarration(ctx context.Context, l *narrationLibrary, r *resolvedRequest, id int64, target int, token string) error {
	var owner int64
	var floor, cmd int
	n := r.narration
	err := s.db.QueryRow(`SELECT n.request_id,n.search_floor,n.search_command FROM request_narrations n JOIN request_log r ON r.id=n.request_id
 WHERE r.instance_id=? AND r.foreign_id=? AND n.author_id=? AND n.library_revision=? AND n.foreign_edition=? AND n.search_book=? ORDER BY n.request_id LIMIT 1`, r.instanceID, r.foreignID, n.AuthorID, n.revision[:], n.ForeignEdition, target).Scan(&owner, &floor, &cmd)
	if err == nil && cmd > 0 {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	latest, matching, err := l.client.NarrationCommandIDs(target)
	if err != nil {
		return err
	}
	if owner != 0 {
		if matching <= floor {
			return errNarrationSearchUncertain
		}
		cmd = matching
	} else {
		status, err := l.target(ctx, r.foreignID, target, *n)
		if err != nil {
			return err
		}
		if status != StatusRequested {
			return errNarrationChanged
		}
		res, err := s.db.Exec(`UPDATE request_narrations SET search_book=?,search_floor=? WHERE request_id=? AND search_book=0 AND EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND lease_token=? AND state='processing')`, target, latest, id, id, token)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return errNarrationChanged
		}
		owner = id
		cmd, err = l.client.SearchNarration(target)
		if err != nil {
			return errNarrationSearchUncertain
		}
	}
	_, err = s.db.Exec(`UPDATE request_narrations SET search_command=? WHERE request_id=? AND search_book=?`, cmd, owner, target)
	return err
}
