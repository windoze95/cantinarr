package request

import (
	"database/sql"
	"errors"
	"fmt"
	"github.com/windoze95/cantinarr-server/internal/bookdiscovery"
	"github.com/windoze95/cantinarr-server/internal/musicdiscovery"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"strings"
	"time"
)

// CatalogRef is public metadata identity, never an arr-native identifier.
type CatalogRef struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

type DeliveryState struct {
	RequestID     int64      `json:"request_id"`
	Format        string     `json:"format,omitempty"`
	State         string     `json:"state"`
	Attempts      int        `json:"attempts"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	Code          string     `json:"code,omitempty"`
	Message       string     `json:"message"`
	CanManage     bool       `json:"can_manage"`
	CanCancel     bool       `json:"can_cancel"`
}

const dispatchLease = 5 * time.Minute

var errBookQuotaCostChanged = errors.New("request allowance cost changed; preview the selected formats again")

func (s *Service) deliveryInstance(userID int64, mediaType, requested string) (string, error) {
	if mediaType == "movie" {
		client, id, err := s.resolveRadarr(userID, requested)
		if err != nil {
			return "", err
		}
		if client == nil {
			return "", ErrArrInstanceInvalid
		}
		return id, nil
	}
	if mediaType == "tv" {
		client, id, err := s.resolveSonarr(userID, requested)
		if err != nil {
			return "", err
		}
		if client == nil {
			return "", ErrArrInstanceInvalid
		}
		return id, nil
	}
	if mediaType == "book" {
		client, id, err := s.resolveChaptarr(userID, requested)
		if err != nil {
			return "", err
		}
		if client == nil {
			return "", fmt.Errorf("chaptarr is not configured for you")
		}
		return id, nil
	}
	if mediaType == "music" {
		client, id, err := s.resolveLidarr(userID, requested)
		if err != nil {
			return "", err
		}
		if client == nil {
			return "", fmt.Errorf("lidarr is not configured for you")
		}
		return id, nil
	}
	return "", fmt.Errorf("unsupported request media type")
}

func validateCatalogRef(mediaType string, ref *CatalogRef) error {
	if ref == nil {
		return nil
	}
	if mediaType == "book" && ref.Provider == "openlibrary" {
		if id := bookdiscovery.WorkID(ref.ID); id != "" {
			ref.ID = id
			return nil
		}
	}
	if mediaType == "music" && (ref.Provider == "musicbrainz" || ref.Provider == "musicbrainz_release") && musicdiscovery.ValidID(ref.ID) {
		return nil
	}
	return fmt.Errorf("invalid catalog reference for this media type")
}

func (s *Service) createCatalogRequest(userID int64, req *CreateRequest, eff effective) (*CreateResponse, error) {
	if req.MediaType == "book" && req.CatalogRef != nil {
		return nil, bookdiscovery.ErrRetired
	}
	if err := validateCatalogRef(req.MediaType, req.CatalogRef); err != nil {
		return nil, err
	}
	instanceID, err := s.deliveryInstance(userID, req.MediaType, strings.TrimSpace(req.InstanceID))
	if err != nil {
		return nil, err
	}
	provider, sourceID := "", ""
	if req.CatalogRef != nil {
		provider, sourceID = req.CatalogRef.Provider, req.CatalogRef.ID
	}
	// Music source callers cannot supply their own native mapping.
	foreignID := req.ForeignID
	if provider != "" {
		foreignID = ""
	}
	if req.Title == "" {
		if req.MediaType == "book" {
			return nil, fmt.Errorf("title is required to add a new book")
		}
		return nil, fmt.Errorf("title is required to add a new album")
	}
	formats := []string{""}
	if req.MediaType == "book" {
		formats = expandBookFormat(normalizeBookFormat(req.BookFormat))
		if req.narration != nil {
			req.quotaKey = "narration:" + foreignID + ":" + req.narration.ForeignEdition
		}
	}
	var priorClaims bool
	if req.MediaType == "book" {
		_ = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_dispatch d JOIN request_log r ON r.id=d.request_id WHERE r.instance_id=? AND r.media_type='book' AND d.book_search_phase!='')`, instanceID).Scan(&priorClaims)
	}
	if (req.previewOnly || req.BookFirstSearch || req.BookQuotaMax != nil || priorClaims) && req.narration == nil {
		s.prepareCatalogQuota(userID, req, instanceID, foreignID, provider, sourceID)
	}
	lockKey := instanceID + "\x00" + provider + ":" + sourceID + ":" + foreignID
	if req.MediaType == "book" {
		lockKey = instanceID + "\x00book-intake"
	}
	if req.MediaType == "music" {
		lockKey = instanceID + "\x00music-intake"
	}
	lock := s.bookLock(lockKey)
	lock.Lock()
	ids, inserted, err := s.saveDelivery(userID, req, instanceID, foreignID, provider, sourceID, formats, eff.RequiresApproval)
	lock.Unlock()
	var exceeded *requestquota.Exceeded
	if req.narration == nil && errors.As(err, &exceeded) {
		// Keep ordinary catalog intake independent of provider latency. When
		// additional units would be refused, a bounded read can prove they
		// are already available/monitored and therefore require no allowance.
		// No database transaction or delivery write spans this read.
		s.prepareCatalogQuota(userID, req, instanceID, foreignID, provider, sourceID)
		lock.Lock()
		ids, inserted, err = s.saveDelivery(userID, req, instanceID, foreignID, provider, sourceID, formats, eff.RequiresApproval)
		lock.Unlock()
	}
	if err != nil {
		return nil, err
	}
	if req.previewOnly {
		return &CreateResponse{QuotaPreview: req.quotaPreview}, nil
	}
	response, err := s.deliveryResponse(userID, ids, req.Title, instanceID, req.CatalogRef)
	if err == nil {
		savedDeliveryState(response)
		if inserted && response.Status == StatusPending && s.notifier != nil {
			s.notifier.NotifyAdmins("request_pending", map[string]interface{}{"media_type": req.MediaType, "title": req.Title, "instance_id": instanceID, "foreign_id": foreignID})
		}
	}
	s.wakeDispatch()

	return response, err
}

// saveDelivery atomically records intent, subscriptions and each format's job.
// A double submission shares pending work, including its approval decision.
func (s *Service) saveDelivery(userID int64, req *CreateRequest, instanceID, foreignID, provider, sourceID string, formats []string, approval bool) ([]int64, bool, error) {
	tx, err := s.beginRequest(userID, req.authority)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	covered := map[string]int64{}
	legacy := map[int64]struct{ format, park string }{}
	query := `SELECT r.id,COALESCE(r.book_format,'both'),COALESCE(r.park_reason,''),EXISTS(SELECT 1 FROM request_dispatch d WHERE d.request_id=r.id) FROM request_log r
 WHERE r.media_type=? AND COALESCE(r.instance_id,'')=? AND (?!='' OR COALESCE(r.foreign_id,'')=? OR EXISTS(SELECT 1 FROM request_dispatch d WHERE d.request_id=r.id AND d.canonical_foreign_id=?) OR EXISTS(SELECT 1 FROM json_each(?) WHERE value=r.foreign_id))
 AND COALESCE(r.catalog_provider,'')=? AND COALESCE(r.catalog_id,'')=? AND r.status='pending'
 AND NOT EXISTS(SELECT 1 FROM request_narrations n WHERE n.request_id=r.id)
 AND (r.media_type='book' OR r.user_id=?) ORDER BY r.id`
	args := []any{req.MediaType, instanceID, provider, foreignID, foreignID, req.quotaAliases, provider, sourceID, userID}
	if req.narration != nil {
		var granted bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM user_instance_grants WHERE user_id=? AND instance_id=?)`, userID, instanceID).Scan(&granted); err != nil {
			return nil, false, err
		}
		if !granted {
			return nil, false, ErrChaptarrInstanceForbidden
		}
		query = `SELECT r.id,r.book_format,COALESCE(r.park_reason,''),1 FROM request_log r JOIN request_narrations n ON n.request_id=r.id
 WHERE r.user_id=? AND r.instance_id=? AND r.foreign_id=? AND n.choice_key=? AND r.status='pending' ORDER BY r.id`
		args = []any{userID, instanceID, foreignID, req.narration.Key}
	}
	if req.MediaType == "music" {
		where, identityArgs, e := musicIdentityWhere(tx, instanceID, foreignID, provider, sourceID)
		if e != nil {
			return nil, false, e
		}
		query = `SELECT r.id,COALESCE(r.book_format,'both'),COALESCE(r.park_reason,''),EXISTS(SELECT 1 FROM request_dispatch d WHERE d.request_id=r.id) FROM request_log r WHERE r.media_type='music' AND r.instance_id=? AND r.user_id=? AND r.status='pending' AND ` + where + ` ORDER BY r.id`
		args = append([]any{instanceID, userID}, identityArgs...)
	}
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	for rows.Next() {
		var id int64
		var format, park string
		var dispatched bool
		if err = rows.Scan(&id, &format, &park, &dispatched); err != nil {
			rows.Close()
			return nil, false, err
		}
		if !dispatched {
			legacy[id] = struct{ format, park string }{format, park}
		}
		if req.MediaType == "book" {
			for _, f := range expandBookFormat(format) {
				covered[f] = id
			}
		} else {
			covered[""] = id
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	// Preserve every existing subscriber's pre-upgrade acceptance before a
	// new subscriber introduces accounting for this shared request. These
	// items intentionally have no charge; later owner transfers cannot turn
	// old work into a new charge, or make a new subscription free.
	legacyIDs := map[int64]bool{}
	for _, id := range covered {
		if id != 0 {
			legacyIDs[id] = true
		}
	}
	for id := range legacyIDs {
		var items int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM request_quota_items WHERE request_id=?`, id).Scan(&items); err != nil {
			return nil, false, err
		}
		if items != 0 {
			continue
		}
		key := catalogQuotaKey(req.MediaType, foreignID, provider, sourceID)
		for _, f := range []string{"", BookFormatEbook, BookFormatAudiobook} {
			_, err = tx.Exec(`INSERT INTO request_quota_items(request_id,user_id,media_type,book_format,unit_key)
 SELECT r.id,sub.user_id,r.media_type,?,? FROM request_log r JOIN (
 SELECT user_id,COALESCE(book_format,'both') AS format FROM request_log WHERE id=?
 UNION SELECT user_id,book_format FROM book_request_waiters WHERE request_id=?) sub
 WHERE r.id=? AND ((r.media_type!='book' AND ?='') OR (r.media_type='book' AND ?!='' AND (sub.format=? OR sub.format='both')))
 ON CONFLICT DO NOTHING`, f, key, id, id, id, f, f, f)
			if err != nil {
				return nil, false, err
			}
		}
	}
	units := []requestquota.Unit{}
	for _, f := range formats {
		key := req.quotaKey
		if key == "" {
			key = catalogQuotaKey(req.MediaType, foreignID, provider, sourceID)
		}
		id := covered[f]
		free := req.quotaFree[f] != ""
		if req.MediaType == "book" {
			var alreadyClaimed bool
			if e := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_dispatch d JOIN request_log r ON r.id=d.request_id WHERE r.instance_id=? AND r.media_type='book' AND d.format=? AND d.book_search_phase!='' AND (r.foreign_id=? OR d.canonical_foreign_id=?))`, instanceID, f, foreignID, foreignID).Scan(&alreadyClaimed); e != nil {
				return nil, false, e
			}
			if alreadyClaimed {
				free = true
				delete(req.quotaFirst, f)
				// Preserve a saved interest without scheduling ambiguous work.
				if req.quotaFree == nil {
					req.quotaFree = map[string]string{}
				}
				req.quotaFree[f] = StatusRequested
			}
		}
		if id != 0 {
			// A known alias follows the accepted acquisition identity.
			var priorKey string
			e := tx.QueryRow(`SELECT unit_key FROM request_quota_items WHERE request_id=? AND book_format=? LIMIT 1`, id, f).Scan(&priorKey)
			if e == nil {
				key = priorKey
			} else if e != sql.ErrNoRows {
				return nil, false, e
			}
			if req.MediaType == "book" {
				// A pending book format is one acquisition. Additional
				// subscriptions share its reservation rather than charge again.
				free = true
			}
		}
		work := ""
		if req.MediaType == "book" && req.quotaFirst[f] {
			work = "book_first_search"
			if id != 0 {
				var reserved bool
				if e := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_quota_items WHERE request_id=? AND book_format=? AND work='book_first_search' AND released_at IS NULL AND charge_id IS NOT NULL)`, id, f).Scan(&reserved); e != nil {
					return nil, false, e
				}
				free = reserved
				// A legacy reservation on a verified monitored format is
				// interest, not consent. Once a reader explicitly opts in,
				// refund the former reservation without losing subscriptions.
				if !reserved && !req.previewOnly {
					if _, e := tx.Exec(`UPDATE request_quota_charges SET refunded_at=?,refund_reason='monitored_interest' WHERE id IN (SELECT charge_id FROM request_quota_items WHERE request_id=? AND book_format=? AND work!='book_first_search' AND delivery_started_at=0 AND user_id!=?) AND refunded_at IS NULL AND NOT EXISTS(SELECT 1 FROM request_quota_items i WHERE i.charge_id=request_quota_charges.id AND i.delivery_started_at>0)`, s.Quotas.Now().UTC().UnixNano(), id, f, userID); e != nil {
						return nil, false, e
					}
					if _, e := tx.Exec(`UPDATE request_quota_items SET charge_id=NULL WHERE request_id=? AND book_format=? AND work!='book_first_search' AND delivery_started_at=0 AND charge_id IN (SELECT id FROM request_quota_charges WHERE refunded_at IS NOT NULL)`, id, f); e != nil {
						return nil, false, e
					}
				}
			}
		}
		units = append(units, requestquota.Unit{Work: work, Key: requestquota.Key{MediaType: req.MediaType, BookFormat: f}, RequestID: id, InstanceID: instanceID, UnitKey: key, Free: free})
	}
	preview, _, err := s.Quotas.Price(tx, userID, units)
	if err != nil {
		return nil, false, err
	}
	if req.previewOnly {
		req.quotaPreview = preview
		return nil, false, nil
	}
	if e := preview.Failure(); e != nil {
		return nil, false, e
	}
	if req.MediaType == "book" && req.BookQuotaMax != nil {
		for _, a := range preview.Allowances {
			if a.MediaType == "book" && a.RequestedUnits > req.BookQuotaMax[a.BookFormat] {
				return nil, false, errBookQuotaCostChanged
			}
		}
	}
	for id, row := range legacy {
		// Revisited pre-upgrade requests retain their approval/import gate.
		state := "approval"
		if row.park == bookParkReasonAuthorImport {
			state = "waiting_library"
		}
		formats := []string{""}
		if req.MediaType == "book" {
			formats = expandBookFormat(row.format)
		}
		for _, format := range formats {
			if _, err = tx.Exec(`INSERT INTO request_dispatch(request_id,format,state) VALUES (?,?,?)`, id, format, state); err != nil {
				return nil, false, err
			}
		}
	}
	missing := []string{}
	for _, f := range formats {
		if covered[f] == 0 {
			missing = append(missing, f)
		}
	}
	inserted := len(missing) > 0
	var createdID int64
	if inserted {
		format := missing[0]
		if len(missing) == 2 {
			format = BookFormatBoth
		}
		park, state := "delivery", "queued"
		if approval {
			park, state = "", "approval"
		}
		res, e := tx.Exec(`INSERT INTO request_log(user_id,tmdb_id,foreign_id,instance_id,media_type,title,book_format,status,search_term,park_reason,catalog_provider,catalog_id)
		 VALUES (?,0,?,?,?,?,?,'pending',?,?,?,?)`, userID, sqlNullStr(foreignID), instanceID, req.MediaType, req.Title, sqlNullStr(format), sqlNullStr(req.SearchTerm), sqlNullStr(park), sqlNullStr(provider), sqlNullStr(sourceID))
		if e != nil {
			return nil, false, e
		}
		id, e := res.LastInsertId()
		if e != nil {
			return nil, false, e
		}
		createdID = id
		if n := req.narration; n != nil {
			if _, err = tx.Exec(`INSERT INTO request_narrations(request_id,choice_key,source_book,source_edition,author_id,foreign_edition,label,library_revision) VALUES(?,?,?,?,?,?,?,?)`, id, n.Key, n.BookID, n.EditionID, n.AuthorID, n.ForeignEdition, n.Label, n.revision[:]); err != nil {
				return nil, false, err
			}
		}
		for _, f := range missing {
			jobState := state
			if req.quotaFree[f] != "" {
				jobState = "complete"
			}
			if _, e = tx.Exec(`INSERT INTO request_dispatch(request_id,format,state,code,book_first_search) VALUES (?,?,?,?,?)`, id, f, jobState, req.quotaFree[f], req.MediaType == "book" && req.quotaFirst[f]); e != nil {
				return nil, false, e
			}
			covered[f] = id
		}
		if _, e = tx.Exec(`UPDATE request_log SET status='requested',park_reason=NULL WHERE id=? AND NOT EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND state!='complete')`, id, id); e != nil {
			return nil, false, e
		}
	}
	if createdID != 0 && req.MediaType == "music" {
		if err = captureRequesterTag(tx, createdID); err != nil {
			return nil, false, err
		}
	}
	ids := []int64{}
	seen := map[int64]bool{}
	for _, f := range formats {
		id := covered[f]
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
		if req.MediaType == "book" {
			// Capture before upserting the subscription: a repeat tap must not
			// backfill an older subscriber. An explicit rejoin after cancelling
			// is a new admission, unlike toggling tagging off and on.
			_, err = tx.Exec(`INSERT INTO request_tag_jobs(request_id,user_id,format)
 SELECT r.id,?,? FROM request_log r JOIN service_instances i ON i.id=r.instance_id
 WHERE r.id=? AND i.tag_requests=1 AND i.service_type='chaptarr'
 AND (? OR (NOT EXISTS(SELECT 1 FROM book_request_waiters bw WHERE bw.request_id=r.id AND bw.user_id=? AND (bw.book_format=? OR bw.book_format='both'))
 AND NOT (r.user_id=? AND (r.book_format=? OR r.book_format='both'))))
 ON CONFLICT(request_id,user_id,format) DO UPDATE SET state='waiting',attempts=0,next_attempt_at=0,
 lease_token='',lease_until=0,message='',tag_label='',applied_at=NULL,updated_at=CURRENT_TIMESTAMP
 WHERE request_tag_jobs.state='cancelled'`, userID, f, id, id == createdID, userID, f, userID, f)
			if err != nil {
				return nil, false, err
			}
			_, err = tx.Exec(`INSERT INTO book_request_waiters(request_id,user_id,book_format) VALUES (?,?,?)
		 ON CONFLICT(request_id,user_id) DO UPDATE SET book_format=CASE WHEN book_request_waiters.book_format=excluded.book_format THEN excluded.book_format ELSE 'both' END`, id, userID, f)
			if err != nil {
				return nil, false, err
			}
		}
	}
	for i := range units {
		units[i].RequestID = covered[units[i].BookFormat]
	}
	if _, err = s.Quotas.Accept(tx, userID, units); err != nil {
		return nil, false, err
	}
	for _, u := range units {
		if u.Work != "book_first_search" {
			continue
		}
		if _, err = tx.Exec(`UPDATE request_dispatch SET book_first_search=1,state=CASE WHEN ? AND state IN ('queued','retry','approval','complete') THEN 'approval' WHEN state='complete' AND code='requested' THEN 'queued' ELSE state END,code=CASE WHEN state='complete' AND code='requested' THEN '' ELSE code END WHERE request_id=? AND format=? AND delivery_started_at=0 AND book_search_phase=''`, approval, u.RequestID, u.BookFormat); err != nil {
			return nil, false, err
		}
		if approval {
			if _, err = tx.Exec(`UPDATE request_log SET approved_by=NULL,decided_at=NULL WHERE id=? AND EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND format=? AND state='approval')`, u.RequestID, u.RequestID, u.BookFormat); err != nil {
				return nil, false, err
			}
		}
		if _, err = tx.Exec(`UPDATE request_log SET park_reason=CASE WHEN EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND state='approval') THEN NULL ELSE 'delivery' END WHERE id=? AND status='pending'`, u.RequestID, u.RequestID); err != nil {
			return nil, false, err
		}
	}
	// Link free subscriptions to the single acquisition charge so an owner
	// withdrawal cannot refund the reservation while another reader still needs it.
	for _, u := range units {
		if u.MediaType != "book" || !u.Free {
			continue
		}
		if _, err = tx.Exec(`UPDATE request_quota_items SET charge_id=(SELECT charge_id FROM request_quota_items WHERE request_id=? AND book_format=? AND charge_id IS NOT NULL AND released_at IS NULL AND (work!='book_first_search' OR ?='book_first_search') LIMIT 1) WHERE request_id=? AND user_id=? AND book_format=? AND charge_id IS NULL AND released_at IS NULL`, u.RequestID, u.BookFormat, u.Work, u.RequestID, userID, u.BookFormat); err != nil {
			return nil, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, false, err
	}
	s.quotaChanged(userID)
	awaitingApproval := false
	if createdID != 0 {
		s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND state='approval')`, createdID).Scan(&awaitingApproval)
	}
	s.notifyCreated(createdID, awaitingApproval)
	return ids, inserted, nil
}
