package request

import (
	"context"
	"errors"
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
	var destReview *destinationReview
	var approvedDestination *savedDestination
	var policy qualityProfilePolicy
	var profileID int
	var blockedCode string
	if override != nil {
		profileID = override.QualityProfileID
	}
	service := destinationService(r.mediaType)
	if service != "" {
		if r.parkReason != "" {
			return nil, errDestinationChanged
		}
		if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), r.mediaType, r.tmdbID); err != nil {
			return nil, err
		}
		if err := checkDestinationAssignment(s.db, r.userID, r.instanceID, service); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" {
		client, instanceID, e := s.resolveRadarr(adminID, r.instanceID)
		if e != nil {
			return nil, e
		}
		if client == nil {
			return nil, fmt.Errorf("radarr is not configured")
		}
		r.instanceID = instanceID
		policy, err = radarrProfilePolicies.read(s.db, r.userID, instanceID)
		if err != nil {
			return nil, err
		}
		var blocked bool
		profileID, blocked, err = checkSavedMovieProfile(client, r, policy, profileID)
		if err != nil {
			return nil, err
		}
		if blocked {
			blockedCode = movieProfileAttention
		}
	}
	if r.mediaType == "tv" {
		policy, blockedCode, err = s.readTVProfileDecision(r, profileID)
		if err != nil {
			return nil, err
		}
		if blockedCode == "" {
			if review, err = s.reviewTVApproval(id, r, override); err != nil {
				return nil, err
			}
		}
	}
	if service != "" && blockedCode == "" {
		if review != nil {
			destReview, err = s.reviewTVDestination(id, r, review.previous)
		} else {
			destReview, err = s.reviewMovieDestination(id, r)
		}
		if err != nil {
			return nil, err
		}
		var selection destinationSelection
		if override != nil {
			selection = override.destinationSelection
		}
		approvedDestination, err = destReview.decision(selection)
		if err != nil {
			return nil, err
		}
		if review != nil && review.previous != review.next &&
			(review.next.destinationConfig.Generation != destReview.config.Generation || review.next.nativeID != approvedDestination.NativeID) {
			return nil, errDestinationChanged
		}
	}
	tx, err := s.beginRequest(r.userID, r.authority)
	if service != "" && errors.Is(err, errRequestAuthorityChanged) {
		return nil, errDestinationChanged
	}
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
	if destReview != nil {
		if err := checkPendingDestinationDecision(tx, id, r); err != nil {
			return nil, err
		}
		if err := destReview.check(tx, id, r.userID); err != nil {
			return nil, err
		}
		if err := storeDestination(tx, id, approvedDestination); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" || r.mediaType == "tv" {
		if err = policy.checkSnapshot(tx, r); err != nil {
			return nil, err
		}
		if r.mediaType == "tv" {
			if err = checkTVProfileSnapshot(tx, id, r); err != nil {
				return nil, err
			}
		}
		if blockedCode != "" {
			if _, err = tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='' WHERE request_id=? AND state IN ('approval','attention')
				AND EXISTS(SELECT 1 FROM request_log WHERE id=? AND status='pending' AND park_reason IS NULL)`, blockedCode, id, id); err != nil {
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
		if profileID != 0 {
			r.qualityProfileID = profileID
		}
		r.tvProfilePinned = r.checksTVProfile(policy)
		if err = s.applyTVApproval(tx, id, r, review); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" && profileID != 0 {
		if _, err = tx.Exec(`UPDATE request_log SET quality_profile_id=?,movie_profile_pinned=? WHERE id=?`, profileID, r.movieProfilePinned || len(policy) != 0, id); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" {
		if _, err = tx.Exec(`UPDATE request_log SET instance_id=? WHERE id=?`, r.instanceID, id); err != nil {
			return nil, err
		}
	}
	queued, err := tx.Exec(`UPDATE request_dispatch SET state='queued',next_attempt_at=0,message='',code=CASE WHEN state='attention' THEN '' ELSE code END WHERE request_id=?
		AND (state='approval' OR (state='attention' AND code IN (?,?,?)))`, id, movieProfileAttention, tvProfileAttention, missingTVAttention)
	if err != nil {
		return nil, err
	}
	if service != "" {
		count, err := queued.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count != 1 {
			return nil, errDestinationChanged
		}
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
	var policy qualityProfilePolicy
	var blockedCode string
	var movieDelivery *movieDeliveryDestination
	var tvDelivery *tvDeliveryDestination
	var authority string
	service := destinationService(r.mediaType)
	if service != "" {
		authority, err = requestAuthority(s.db, r.userID)
		if err != nil {
			return nil, err
		}
		if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), r.mediaType, r.tmdbID); err != nil {
			return nil, err
		}
	}
	if r.mediaType == "movie" {
		policy, err = radarrProfilePolicies.read(s.db, r.userID, r.instanceID)
		if err != nil {
			return nil, err
		}
		if len(policy) != 0 || r.movieProfilePinned {
			client, _, err := s.resolveRadarr(r.userID, r.instanceID)
			if err != nil {
				return nil, err
			}
			_, blocked, err := checkSavedMovieProfile(client, r, policy, 0)
			if err != nil {
				return nil, err
			}
			if blocked {
				blockedCode = movieProfileAttention
			}
		}
	}
	if r.mediaType == "tv" {
		if _, err = s.deliveryInstance(r.userID, r.mediaType, r.instanceID); err != nil {
			return nil, err
		}
		policy, blockedCode, err = s.readTVProfileDecision(r, 0)
		if err != nil {
			return nil, err
		}
	}
	// Rechecking a pending profile only returns the row to approval. The
	// administrator needs that decision dialog to replace an unavailable root.
	if service != "" && blockedCode == "" && r.parkReason != "" {
		if r.mediaType == "movie" {
			movieDelivery, err = s.prepareMovieDeliveryDestination(id, r)
		} else {
			tvDelivery, err = s.retryTVDestination(id, r)
		}
		if err != nil {
			return nil, err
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
	if service != "" {
		if userID != r.userID {
			if err := destinationAdmin(tx, userID); err != nil {
				return nil, err
			}
		}
		if err := checkDestinationAuthority(tx, r, authority, service); err != nil {
			return nil, err
		}
		var unchanged bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_log WHERE id=? AND status='pending' AND instance_id=?
			AND COALESCE(park_reason,'')=?)`, id, r.instanceID, r.parkReason).Scan(&unchanged); err != nil {
			return nil, err
		}
		if !unchanged {
			return nil, errDestinationChanged
		}
		if movieDelivery != nil {
			if err := movieDelivery.check(tx, id, r.userID); err != nil {
				return nil, err
			}
			if movieDelivery.before == nil {
				if err := storeDestination(tx, id, movieDelivery.saved); err != nil {
					return nil, err
				}
			}
		}
		if tvDelivery != nil {
			if err := tvDelivery.check(tx, id, r.userID); err != nil {
				return nil, err
			}
			if tvDelivery.before == nil {
				if err := storeDestination(tx, id, tvDelivery.saved); err != nil {
					return nil, err
				}
			}
		}
	}
	if r.mediaType == "movie" || r.mediaType == "tv" {
		if err = policy.checkSnapshot(tx, r); err != nil {
			return nil, err
		}
		if r.mediaType == "tv" {
			if err = checkTVProfileSnapshot(tx, id, r); err != nil {
				return nil, err
			}
		}
		if blockedCode != "" {
			if _, err = tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='',next_attempt_at=0 WHERE request_id=? AND state IN ('approval','queued','retry','attention')
				AND EXISTS(SELECT 1 FROM request_log WHERE id=? AND status='pending')`, blockedCode, id, id); err != nil {
				return nil, err
			}
			if err = tx.Commit(); err != nil {
				return nil, err
			}
			s.notifyDelivery(id, "attention")
			return s.deliveryResponse(r.userID, []int64{id}, r.title, r.instanceID, nil)
		}
	}

	if r.mediaType == "book" {
		if _, err = tx.Exec(`UPDATE request_dispatch SET state='approval',code=CASE WHEN delivery_started_at>0 THEN 'book_search_resume' ELSE '' END,message='',next_attempt_at=0 WHERE request_id=? AND (?='' OR format=?) AND state='attention' AND code='book_search_policy' AND book_search_phase='' AND EXISTS(SELECT 1 FROM request_log r JOIN users u ON u.id=r.user_id WHERE r.id=request_dispatch.request_id AND r.approved_by IS NULL AND (u.role!='admin' AND COALESCE((SELECT require_approval FROM user_request_settings WHERE user_id=u.id),(SELECT json_extract(value,'$.require_approval') FROM settings WHERE key='request_settings'),0) OR EXISTS(SELECT 1 FROM request_quota_items i JOIN users cu ON cu.id=i.user_id WHERE i.request_id=r.id AND i.book_format=request_dispatch.format AND i.work='book_first_search' AND i.released_at IS NULL AND cu.role!='admin' AND COALESCE((SELECT require_approval FROM user_request_settings WHERE user_id=cu.id),(SELECT json_extract(value,'$.require_approval') FROM settings WHERE key='request_settings'),0))))`, id, format, format); err != nil {
			return nil, err
		}
		for _, f := range []string{BookFormatEbook, BookFormatAudiobook} {
			if format != "" && format != f {
				continue
			}
			var code string
			if e := tx.QueryRow(`SELECT code FROM request_dispatch WHERE request_id=? AND format=? AND state='attention'`, id, f).Scan(&code); e != nil || code != "book_search_policy" {
				continue
			}
			if s.checkBookDispatchPolicy(tx, id, f) == nil {
				if _, err = tx.Exec(`UPDATE request_dispatch SET state='queued',code=CASE WHEN delivery_started_at>0 THEN 'book_search_resume' ELSE '' END,message='',next_attempt_at=0,attempts=0 WHERE request_id=? AND format=? AND state='attention' AND code='book_search_policy'`, id, f); err != nil {
					return nil, err
				}
			}
		}
		if _, err = tx.Exec(`UPDATE request_log SET park_reason=NULL WHERE id=? AND EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND state='approval')`, id, id); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec(`UPDATE request_dispatch SET state=CASE WHEN (SELECT park_reason FROM request_log WHERE id=?) IS NULL THEN 'approval' ELSE 'queued' END,attempts=0,next_attempt_at=0,message='',code=CASE WHEN code IN ('import_failed','import_cancelled','manual_import_retry') THEN 'manual_import_retry' ELSE '' END WHERE request_id=? AND (?='' OR format=?) AND state IN ('attention','needs_match','retry') AND code!='book_search_uncertain' AND code!='book_search_policy' AND EXISTS(SELECT 1 FROM request_log WHERE id=? AND status='pending')`, id, id, format, format, id)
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
