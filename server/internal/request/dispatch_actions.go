package request

import (
	"context"
	"fmt"

	"github.com/windoze95/cantinarr-server/internal/bookdiscovery"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
)

func (s *Service) approveDelivery(adminID, id int64, override *DecisionOverride) (*CreateResponse, error) {
	if !s.userIsAdmin(adminID) {
		return nil, fmt.Errorf("only admins can approve requests")
	}
	r, _, err := s.loadRequest(id)
	if err != nil {
		return nil, err
	}
	var retired int
	if s.db.QueryRow(`SELECT COUNT(*) FROM request_dispatch WHERE request_id=? AND code='catalog_retired'`, id).Scan(&retired) == nil && retired > 0 {
		return nil, bookdiscovery.ErrRetired
	}
	if r.parkReason == bookParkReasonAuthorImport {
		return nil, fmt.Errorf("the request completes automatically once the import lands")
	}
	if override != nil && override.BookFormat != "" && normalizeBookFormat(override.BookFormat) != r.bookFormat {
		return nil, fmt.Errorf("approve the saved formats; additional formats require a separate request")
	}
	r.authority, err = requestAuthority(s.db, r.userID)
	if err != nil {
		return nil, err
	}
	var review *tvApproval
	var moviePolicy movieProfilePolicy
	var profileID int
	var profileBlocked bool
	if r.mediaType == "movie" {
		client, instanceID, e := s.resolveRadarr(adminID, r.instanceID)
		if e != nil {
			return nil, e
		}
		if client == nil {
			return nil, fmt.Errorf("radarr is not configured")
		}
		r.instanceID = instanceID
		moviePolicy, err = readMovieProfilePolicy(s.db, r.userID, instanceID)
		if err != nil {
			return nil, err
		}
		if override != nil {
			profileID = override.QualityProfileID
		}
		profileID, profileBlocked, err = checkSavedMovieProfile(client, r, moviePolicy, profileID)
		if err != nil {
			return nil, err
		}
	}
	if r.mediaType == "tv" {
		if review, err = s.reviewTVApproval(id, r, override); err != nil {
			return nil, err
		}
	}
	tx, err := s.beginRequest(r.userID, r.authority)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	role, err := requestquota.Role(tx, adminID)
	if err != nil {
		return nil, err
	}
	if role != "admin" {
		return nil, ErrTVMatchAdmin
	}
	if r.mediaType == "movie" {
		if err = moviePolicy.checkSnapshot(tx, r); err != nil {
			return nil, err
		}
		if profileBlocked {
			if _, err = tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='' WHERE request_id=? AND state='approval'`, movieProfileAttention, id); err != nil {
				return nil, err
			}
			if err = tx.Commit(); err != nil {
				return nil, err
			}
			s.notifyDelivery(id, "attention")
			return s.deliveryResponse(r.userID, []int64{id}, r.title, r.instanceID, nil)
		}
	}
	res, err := tx.Exec(`UPDATE request_log SET approved_by=?,decided_at=CURRENT_TIMESTAMP,park_reason='delivery' WHERE id=? AND user_id=? AND status='pending' AND park_reason IS NULL`, adminID, id, r.userID)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, fmt.Errorf("this request is not waiting for approval")
	}
	if review != nil {
		if err = s.applyTVApproval(tx, id, r, review); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" && profileID != 0 {
		if _, err = tx.Exec(`UPDATE request_log SET quality_profile_id=?,movie_profile_pinned=? WHERE id=?`, profileID, r.movieProfilePinned || len(moviePolicy) != 0, id); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" {
		if _, err = tx.Exec(`UPDATE request_log SET instance_id=? WHERE id=?`, r.instanceID, id); err != nil {
			return nil, err
		}
	}
	if _, err = tx.Exec(`UPDATE request_dispatch SET state='queued',next_attempt_at=0,message='',code=CASE WHEN state='attention' THEN '' ELSE code END WHERE request_id=?
		AND (state='approval' OR (? AND state='attention' AND code=?))`, id, r.mediaType == "movie", movieProfileAttention); err != nil {
		return nil, err
	}
	if r.mediaType == "music" {
		// A legacy pending approval can predate request_dispatch. Only an
		// explicit approval enrolls it, in the same decision transaction.
		if _, err := tx.Exec(`INSERT INTO request_dispatch(request_id,format,state) VALUES (?,'','queued') ON CONFLICT(request_id,format) DO NOTHING`, id); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.quotaRequestChanged(id)
	if r.mediaType == "movie" {
		s.dispatchRequest(context.Background(), id)
		if saved, _, e := s.loadRequest(id); e == nil {
			r.title = saved.title
		}
	}
	if s.notifier != nil {
		audience := []bookRequestSubscriber{{UserID: r.userID, BookFormat: r.bookFormat}}
		if r.mediaType == "book" {
			if subscribers, e := s.bookRequestAudience(id, r.userID, r.bookFormat); e == nil {
				audience = subscribers
			}
		}
		for _, subscriber := range audience {
			data := map[string]interface{}{"request_id": id, "tmdb_id": r.tmdbID, "media_type": r.mediaType, "foreign_id": r.foreignID, "title": r.title, "instance_id": r.instanceID, "decision": "approved", "status": StatusRequested, "book_format": subscriber.BookFormat}
			if r.narration != nil {
				data["exact_narration"] = true
			}
			s.notifier.NotifyUser(subscriber.UserID, "request_decision", data)
		}
	}
	if r.mediaType == "book" {
		s.wakeDispatch()
	} else if r.mediaType != "movie" {
		s.dispatchRequest(context.Background(), id)
	}
	if r.mediaType == "tv" {
		return s.tvDeliveryResponse(r.userID, id)
	}
	return s.deliveryResponse(r.userID, []int64{id}, r.title, r.instanceID, nil)
}

// DeliveryAction manages saved intent without running an upstream delivery.
func (s *Service) DeliveryAction(ctx context.Context, userID, id int64, action, foreignID string, requestedFormat ...string) (*CreateResponse, error) {
	r, status, err := s.loadRequest(id)
	if err != nil {
		return nil, err
	}
	format := ""
	if len(requestedFormat) > 0 {
		format = requestedFormat[0]
	}
	if format != "" && (r.mediaType != "book" || (format != BookFormatEbook && format != BookFormatAudiobook)) {
		return nil, fmt.Errorf("choose ebook or audiobook")
	}
	admin := s.userIsAdmin(userID)
	if action == "cancel" {
		return s.cancelDelivery(userID, id, r, admin)
	}
	if !admin && r.userID != userID {
		return nil, fmt.Errorf("only the requester or an admin can change this request")
	}
	if status != StatusPending {
		return nil, fmt.Errorf("this request is no longer waiting for delivery")
	}
	if action != "cancel" {
		if _, err = s.deliveryInstance(userID, r.mediaType, r.instanceID); err != nil {
			return nil, err
		}
	}
	if !s.hasDispatch(id) {
		return nil, fmt.Errorf("this request has no saved delivery")
	}
	var provider, sourceID string
	if err = s.db.QueryRow(`SELECT COALESCE(catalog_provider,''),COALESCE(catalog_id,'') FROM request_log WHERE id=?`, id).Scan(&provider, &sourceID); err != nil {
		return nil, err
	}
	if action == "confirm" {
		return nil, bookdiscovery.ErrRetired
	}
	if provider == "openlibrary" {
		var confirmed bool
		s.db.QueryRow(`SELECT match_confirmed FROM request_log WHERE id=?`, id).Scan(&confirmed)
		if !s.verifiedBookBinding(id, r.foreignID, confirmed) {
			return nil, bookdiscovery.ErrRetired
		}
	}
	if action != "confirm" && action != "retry" {
		return nil, fmt.Errorf("unsupported delivery action")
	}
	// Recheck current access before re-queuing saved intent.
	if _, err = s.deliveryInstance(userID, r.mediaType, r.instanceID); err != nil {
		return nil, err
	}
	var moviePolicy movieProfilePolicy
	var profileBlocked bool
	if r.mediaType == "movie" {
		moviePolicy, err = readMovieProfilePolicy(s.db, r.userID, r.instanceID)
		if err != nil {
			return nil, err
		}
		if len(moviePolicy) != 0 || r.movieProfilePinned {
			client, _, err := s.resolveRadarr(r.userID, r.instanceID)
			if err != nil {
				return nil, err
			}
			_, profileBlocked, err = checkSavedMovieProfile(client, r, moviePolicy, 0)
			if err != nil {
				return nil, err
			}
		}
	}
	tx, err := requestquota.Begin(s.db)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var processing int
	if err = tx.QueryRow(`SELECT COUNT(*) FROM request_dispatch WHERE request_id=? AND state='processing'`, id).Scan(&processing); err != nil {
		return nil, err
	}
	if processing > 0 {
		return nil, fmt.Errorf("delivery is in progress; refresh before changing this request")
	}
	if r.mediaType == "movie" {
		if err = moviePolicy.checkSnapshot(tx, r); err != nil {
			return nil, err
		}
		if profileBlocked {
			if _, err = tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='',next_attempt_at=0 WHERE request_id=? AND state IN ('approval','queued','retry','attention')`, movieProfileAttention, id); err != nil {
				return nil, err
			}
			if err = tx.Commit(); err != nil {
				return nil, err
			}
			s.notifyDelivery(id, "attention")
			return s.deliveryResponse(r.userID, []int64{id}, r.title, r.instanceID, nil)
		}
	}

	_, err = tx.Exec(`UPDATE request_dispatch SET state=CASE WHEN (SELECT park_reason FROM request_log WHERE id=?) IS NULL THEN 'approval' ELSE 'queued' END,attempts=0,next_attempt_at=0,message='',code=CASE WHEN code IN ('import_failed','import_cancelled','manual_import_retry') THEN 'manual_import_retry' ELSE '' END WHERE request_id=? AND (?='' OR format=?) AND state IN ('attention','needs_match','retry') AND EXISTS(SELECT 1 FROM request_log WHERE id=? AND status='pending')`, id, id, format, format, id)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.wakeDispatch()
	s.notifyDelivery(id, "queued")
	var ref *CatalogRef
	if provider != "" {
		ref = &CatalogRef{Provider: provider, ID: sourceID}
	}
	return s.deliveryResponse(r.userID, []int64{id}, r.title, r.instanceID, ref)
}
