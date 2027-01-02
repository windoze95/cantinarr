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
var errBookSearchPolicy = errors.New("book delivery needs current approval or allowance")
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
		if len(candidate.LastSearchTime) > 0 && json.Unmarshal(candidate.LastSearchTime, &ts) == nil && ts != nil {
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
		if err := s.checkBookDispatchPolicy(tx, id, format); err != nil {
			return err
		}
		var allowed bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_log r JOIN users u ON u.id=r.user_id JOIN service_instances i ON i.id=r.instance_id AND i.service_type='chaptarr' WHERE r.id=? AND i.id=? AND (u.role='admin' OR EXISTS(SELECT 1 FROM user_instance_grants g WHERE g.user_id=u.id AND g.instance_id=i.id)))`, id, instanceID).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrChaptarrInstanceForbidden
		}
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

// Never replay a previously claimed search, even if provider state changed.
func (s *Service) priorBookSearch(id int64, instanceID, foreignID, format string, recordID int) (string, error) {
	var phase string
	var savedRecord int
	err := s.db.QueryRow(`SELECT d.book_search_phase,d.book_record_id FROM request_dispatch d JOIN request_log r ON r.id=d.request_id
 WHERE r.media_type='book' AND r.instance_id=? AND d.format=? AND d.book_search_phase!=''
 AND (r.id=? OR r.foreign_id=? OR d.canonical_foreign_id=? OR (? > 0 AND d.book_record_id=?))
 ORDER BY CASE d.book_search_phase WHEN 'claimed' THEN 0 ELSE 1 END LIMIT 1`, instanceID, format, id, foreignID, foreignID, recordID, recordID).Scan(&phase, &savedRecord)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err == nil && phase == "accepted" && recordID > 0 && savedRecord != recordID {
		// The accepted operation belongs to a different native record. Do
		// not treat it as evidence of success for this replacement.
		return "claimed", nil
	}
	return phase, err
}

// Search only after a durable exact-target claim. In particular an accepted
// claim is a local no-op, not a transport error.
func (s *Service) dispatchExactBookSearch(client *chaptarr.Client, r *resolvedRequest, actorID int64, instanceID string, bookID int) error {
	if _, _, err := s.resolveChaptarr(actorID, instanceID); err != nil {
		return err
	}
	claimed, err := r.beforeMonitoredBookSearch(bookID)
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	if _, err = client.SearchBookExact(bookID); err != nil {
		return errBookFirstSearchUncertain
	}
	if err = r.afterMonitoredBookSearch(bookID); err != nil {
		return errBookFirstSearchUncertain
	}
	return nil
}

// Check current owner policy inside the same write transaction as delivery
// admission. A shared reservation is never charged a second time, but it
// cannot bypass a new owner's stricter approval or allowance.
func (s *Service) checkBookDispatchPolicy(tx *sql.Tx, id int64, format string) error {
	var userID, approver int64
	var role string
	var approval bool
	if err := tx.QueryRow(`SELECT r.user_id, COALESCE(r.approved_by,0), u.role,
 COALESCE((SELECT require_approval FROM user_request_settings WHERE user_id=u.id),
 (SELECT json_extract(value,'$.require_approval') FROM settings WHERE key='request_settings'),0)
 FROM request_log r JOIN users u ON u.id=r.user_id WHERE r.id=?`, id).Scan(&userID, &approver, &role, &approval); err != nil {
		return err
	}
	var explicit bool
	if err := tx.QueryRow(`SELECT book_first_search FROM request_dispatch WHERE request_id=? AND format=?`, id, format).Scan(&explicit); err != nil {
		return err
	}
	if explicit {
		var consenting int64
		var requiresApproval bool
		if err := tx.QueryRow(`SELECT i.user_id,u.role!='admin' AND COALESCE((SELECT require_approval FROM user_request_settings WHERE user_id=u.id),(SELECT json_extract(value,'$.require_approval') FROM settings WHERE key='request_settings'),0) FROM request_quota_items i JOIN users u ON u.id=i.user_id JOIN request_log r ON r.id=i.request_id WHERE i.request_id=? AND i.book_format=? AND i.work='book_first_search' AND i.released_at IS NULL AND (u.role='admin' OR EXISTS(SELECT 1 FROM user_instance_grants g WHERE g.user_id=u.id AND g.instance_id=r.instance_id)) ORDER BY (i.user_id=r.user_id) DESC,i.user_id LIMIT 1`, id, format).Scan(&consenting, &requiresApproval); err != nil {
			return errBookSearchPolicy
		}
		if requiresApproval && approver == 0 {
			return errBookSearchPolicy
		}
		if consenting != userID {
			userID = consenting
			if err := tx.QueryRow(`SELECT role FROM users WHERE id=?`, userID).Scan(&role); err != nil {
				return err
			}
		}
	}
	if role == "admin" {
		return nil
	}
	if approval && approver == 0 {
		return errBookSearchPolicy
	}
	v, err := s.Quotas.Read(tx, userID)
	if err != nil {
		return err
	}
	var ownCharge bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_quota_items i JOIN request_quota_charges c ON c.id=i.charge_id
 WHERE i.request_id=? AND i.user_id=? AND i.book_format=? AND i.released_at IS NULL AND c.user_id=? AND c.refunded_at IS NULL)`, id, userID, format, userID).Scan(&ownCharge); err != nil {
		return err
	}
	for _, a := range v.Allowances {
		if a.MediaType != "book" || a.BookFormat != format || a.Count == nil {
			continue
		}
		if a.Used > *a.Count || (!ownCharge && a.Used >= *a.Count) {
			return errBookSearchPolicy
		}
	}
	return nil
}
