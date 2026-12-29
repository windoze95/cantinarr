package request

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
)

var errBookFirstSearchUncertain = errors.New("book search could not be confirmed")
var errBookFirstSearchAccepted = errors.New("book search already accepted")

// Explicit null proves no recorded search. Omission means null only when
// another entry demonstrates the generic BookResource timestamp is supported
// by this library response. Older/unknown payloads remain conservative.
func bookFirstSearchEligible(books []chaptarr.Book, book chaptarr.Book) bool {
	if !book.Statistics.FileCountKnown || book.Statistics.BookFileCount != 0 {
		return false
	}
	raw := bytes.TrimSpace(book.LastSearchTime)
	if bytes.Equal(raw, []byte("null")) {
		return true
	}
	if len(raw) > 0 {
		return false
	} // prior timestamp or malformed/unknown evidence
	for _, candidate := range books {
		var ts *time.Time
		if len(candidate.LastSearchTime) > 0 && json.Unmarshal(candidate.LastSearchTime, &ts) == nil {
			return true
		}
	}
	return false
}

// The precise native record, format and instance are serialized by the
// ordinary delivery lease. Persist before the POST; an uncertain response
// never causes a second automatic command, even after a restart/new request.
func (s *Service) claimMonitoredBookSearch(ctx context.Context, id int64, format, token, instanceID string, bookID int) (bool, error) {
	if bookID <= 0 || (format != BookFormatEbook && format != BookFormatAudiobook) {
		return false, errBookFirstSearchUncertain
	}
	err := s.startDeliveryChecked(ctx, id, format, token, func(tx *sql.Tx) error {
		var phase string
		err := tx.QueryRow(`SELECT d.book_search_phase FROM request_dispatch d JOIN request_log r ON r.id=d.request_id
            WHERE r.media_type='book' AND r.instance_id=? AND d.format=? AND d.book_record_id=? AND d.book_search_phase!=''
            ORDER BY CASE d.book_search_phase WHEN 'claimed' THEN 0 ELSE 1 END LIMIT 1`, instanceID, format, bookID).Scan(&phase)
		if err == nil {
			if phase == "accepted" {
				return errBookFirstSearchAccepted
			}
			return errBookFirstSearchUncertain
		}
		if err != sql.ErrNoRows {
			return err
		}
		res, err := tx.Exec(`UPDATE request_dispatch SET book_search_phase='claimed',book_record_id=? WHERE request_id=? AND format=? AND lease_token=? AND state='processing' AND book_search_phase=''`, bookID, id, format, token)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errBookFirstSearchUncertain
		}
		return nil
	})
	if errors.Is(err, errBookFirstSearchAccepted) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) acceptMonitoredBookSearch(id int64, format, token string, bookID int) error {
	res, err := s.db.Exec(`UPDATE request_dispatch SET book_search_phase='accepted' WHERE request_id=? AND format=? AND lease_token=? AND state='processing' AND book_record_id=? AND book_search_phase='claimed'`, id, format, token, bookID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errBookFirstSearchUncertain
	}
	return nil
}
