package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"
)

// Pride and Prejudice already has an ordinary audiobook. These fictional
// recordings are separate copies: requesting one never replaces that file.
const demoNarrationWork = "1885"
const demoNarrationSource = 2

type demoNarrationEdition struct {
	ID, CopyID   int
	Narrator     string
	Presentation string
}

var demoNarrationEditions = []demoNarrationEdition{
	{2001, 201, "Mara Vale", "Unabridged · 11h 42m"},
	{2002, 202, "Elias Rowan", "Unabridged · 12h 18m"},
	{2003, 0, "", "Uncredited recording"},
}

type demoNarrationSelection struct {
	Edition demoNarrationEdition
	Key     string
}

type demoNarrationInput struct {
	Instance string `json:"instance_id"`
	Work     string `json:"foreign_id"`
	BookID   int    `json:"book_id"`
	Key      string `json:"key"`
}

func (e demoNarrationEdition) label() string {
	if e.Narrator == "" {
		return e.Presentation
	}
	return e.Narrator + " · " + e.Presentation
}

func (e demoNarrationEdition) key(inst *DemoInstance) string {
	return reqRevision("narration", inst.ID, inst.RequestGeneration, inst.URL, demoNarrationWork, demoNarrationSource, e)
}

func demoNarrationEditionForCopy(bookID int) (demoNarrationEdition, bool) {
	for _, edition := range demoNarrationEditions {
		if bookID > 0 && edition.CopyID == bookID {
			return edition, true
		}
	}
	return demoNarrationEdition{}, false
}

func demoNarrationLive(edition demoNarrationEdition) string {
	chapMu.Lock()
	defer chapMu.Unlock()
	return chapLockedNarrationLive(edition)
}

func chapLockedNarrationLive(edition demoNarrationEdition) string {
	if copy := chapRecToBook[edition.CopyID]; copy != nil {
		if state := chapRecStates[edition.CopyID]; state == nil || !state.InLibrary {
			return "unsupported"
		}
		if copy.Formats[bookFormatAudiobook].Downloaded {
			return statusAvailable
		}
		if chapLockedQueueHas(edition.CopyID) {
			return statusRequested
		}
		return "unsupported"
	}
	if edition.CopyID == 0 {
		return "unsupported"
	}
	return "requestable"
}

func demoNarrationSourceExists() bool {
	chapMu.Lock()
	defer chapMu.Unlock()
	return chapLockedNarrationSourceExists()
}

func chapLockedNarrationSourceExists() bool {
	source, state := chapRecToBook[demoNarrationSource], chapRecStates[demoNarrationSource]
	return source != nil && source.ForeignID == demoNarrationWork && state != nil && state.InLibrary
}

func demoNarrationsHandler(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	q := r.URL.Query()
	in := demoNarrationInput{Instance: q.Get("instance_id"), Work: q.Get("foreign_id")}
	in.BookID, _ = strconv.Atoi(q.Get("book_id"))
	if r.Method == http.MethodPost {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil || decoder.Decode(new(any)) != io.EOF ||
			in.BookID <= 0 || !reqValidToken(in.Key) {
			writeErr(w, http.StatusBadRequest, "Choose a recording from this library.")
			return
		}
	}
	if in.Instance == "" || in.Work == "" {
		writeErr(w, http.StatusBadRequest, "Select a book in an assigned library.")
		return
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	inst := instMgmtResolve(in.Instance)
	if inst == nil || inst.ServiceType != serviceChaptarr || !userAssignedInstance(u, inst.ID) {
		writeErr(w, http.StatusForbidden, "You no longer have access to this library.")
		return
	}
	book, found := bookByForeignID(in.Work)
	work := in.Work
	if found {
		work = book.ForeignID
	}
	validSource := inst.ID == instChaptarr && work == demoNarrationWork && in.BookID == demoNarrationSource && demoNarrationSourceExists()
	rows := dlvRowsFor(u.ID, mediaTypeBook, work, 0, inst.ID)
	byEdition := map[int]*reqLogRow{}
	for _, row := range rows {
		if row.Narration != nil && byEdition[row.Narration.Edition.ID] == nil {
			byEdition[row.Narration.Edition.ID] = row
		}
	}
	if r.Method == http.MethodGet {
		if in.BookID > 0 && !validSource && len(byEdition) == 0 {
			writeErr(w, http.StatusConflict, "This recording or library changed. Refresh the narrations and choose again.")
			return
		}
		choices := []map[string]any{}
		for _, edition := range demoNarrationEditions {
			row := byEdition[edition.ID]
			if !validSource && row == nil {
				continue
			}
			choice := map[string]any{"label": edition.label(), "status": "unchecked"}
			if validSource && (row == nil || row.Narration.Key == edition.key(inst)) {
				choice["status"] = demoNarrationLive(edition)
				if choice["status"] != "unsupported" {
					choice["key"] = edition.key(inst)
				}
			}
			if row != nil {
				dlvMu.Lock()
				choice["receipt"] = dlvStateView(row)
				dlvMu.Unlock()
			}
			choices = append(choices, choice)
		}
		writeJSON(w, http.StatusOK, map[string]any{"choices": choices})
		return
	}
	for _, edition := range demoNarrationEditions {
		if !validSource || edition.CopyID == 0 || edition.key(inst) != in.Key {
			continue
		}
		if previous := byEdition[edition.ID]; previous != nil && previous.Status != statusDenied {
			writeJSON(w, http.StatusOK, dlvReceipt(previous, true))
			return
		}
		if live := demoNarrationLive(edition); live == "unsupported" || live == statusAvailable {
			break
		}
		if !rqCharge(u, mediaTypeBook, bookFormatAudiobook, 1) {
			rqExceeded(w, u, rqKey{MediaType: mediaTypeBook, BookFormat: bookFormatAudiobook})
			return
		}
		row := &reqLogRow{
			UserID: u.ID, ForeignID: work, MediaType: mediaTypeBook, InstanceID: inst.ID,
			Title: book.Title + " · " + edition.label(), BookFormat: bookFormatAudiobook,
			Status: statusPending, RequestedAt: time.Now(), Narration: &demoNarrationSelection{edition, in.Key},
		}
		reqMu.Lock()
		row.ID = reqNextID
		reqNextID++
		reqLog = append(reqLog, row)
		pending := reqLockedPendingCount()
		reqMu.Unlock()
		if reqEffectivePolicy(u).RequireApproval {
			wsToAdmins(evtRequestPending, map[string]any{
				"request_id": row.ID, "tmdb_id": 0, "media_type": mediaTypeBook, "foreign_id": work,
				"title": row.Title, "instance_id": inst.ID, "pending_count": pending, "book_format": bookFormatAudiobook,
			})
		} else {
			demoDispatchNarration(*row)
		}
		writeJSON(w, http.StatusOK, dlvReceipt(dlvRowByID(row.ID), true))
		return
	}
	writeErr(w, http.StatusConflict, "This recording or library changed. Refresh the narrations and choose again.")
}

// Approval and retries hold reqRoutingMu, so they cannot start two searches
// for the same target. The import changes only the selected native copy.
func demoDispatchNarration(row reqLogRow) {
	edition := row.Narration.Edition
	inst := instMgmtResolve(row.InstanceID)
	code, status := "narration_changed", statusPending
	started := false
	if inst == nil || !userAssignedInstance(userByID(row.UserID), row.InstanceID) {
		code = "access_unavailable"
	} else if edition.key(inst) == row.Narration.Key {
		chapMu.Lock()
		live := "unsupported"
		if chapLockedNarrationSourceExists() {
			live = chapLockedNarrationLive(edition)
		}
		switch live {
		case "requestable":
			source := chapBooksByFID[row.ForeignID]
			copy := *source
			copy.Formats = map[string]*DemoBookFormat{
				bookFormatAudiobook: {BookID: edition.CopyID, Monitored: true},
			}
			chapRecToBook[edition.CopyID] = &copy
			chapRecFormat[edition.CopyID] = bookFormatAudiobook
			chapRecStates[edition.CopyID] = &chapRecState{InLibrary: true, Quality: "M4B"}
			chapLockedEnqueue(edition.CopyID)
			started = true
			fallthrough
		case statusRequested:
			code, status = "narration_search_accepted", statusRequested
		case statusAvailable:
			code, status = "narration_file_verified", statusRequested
		}
		chapMu.Unlock()
	}
	reqMu.Lock()
	for _, target := range reqLog {
		if target.ID == row.ID {
			target.Status, target.DeliveryCode = status, code
			target.ParkReason = ""
			if status == statusPending {
				target.ParkReason = reqParkReasonDelivery
			}
			break
		}
	}
	reqMu.Unlock()
	if started {
		time.AfterFunc(31*time.Second, func() { demoImportNarration(edition) })
		chapArrQueueChangedPing()
	}
	if row.ParkReason == "" && row.Status == statusPending {
		wsToUser(row.UserID, evtRequestDecision, map[string]any{
			"request_id": row.ID, "decision": "approved", "tmdb_id": 0, "media_type": mediaTypeBook,
			"title": row.Title, "status": statusRequested, "foreign_id": row.ForeignID,
			"book_format": bookFormatAudiobook, "instance_id": row.InstanceID, "exact_narration": true,
		})
	}
}

func demoImportNarration(edition demoNarrationEdition) {
	chapMu.Lock()
	book := chapRecToBook[edition.CopyID]
	if book == nil || !chapLockedQueueHas(edition.CopyID) {
		chapMu.Unlock()
		return
	}
	chapLockedMakeAvailable(book, chapMetaByFID[book.ForeignID], bookFormatAudiobook, book.Formats[bookFormatAudiobook])
	chapMu.Unlock()
	bookRecentEnsureSeeded()
	reqMu.Lock()
	bookRecentItems = append(bookRecentItems, bookRecentItem{
		BookID: edition.CopyID, ForeignID: book.ForeignID, Title: book.Title + " · " + edition.label(),
		Format: bookFormatAudiobook, Cover: book.CoverPath(), ImportedAt: time.Now(), EditionID: edition.ID,
	})
	reqMu.Unlock()
	chapArrQueueChangedPing()
}
