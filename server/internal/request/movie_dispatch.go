package request

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
)

func (s *Service) createMovieRequest(r *resolvedRequest, approval bool, explicitProfile int, canChoose bool) (*CreateResponse, error) {
	if r.tmdbID <= 0 {
		return nil, errors.New("tmdb_id is required for movie requests")
	}
	client, initialInstance, err := s.resolveRadarr(r.userID, r.instanceID)
	if err != nil {
		return nil, err
	}
	if client == nil && !approval {
		return nil, errors.New("radarr is not configured")
	}
	if r.requestMode == RequestModeMissing && s.mediaAvailability != nil && client != nil {
		media, e := s.mediaLookup(context.Background(), r.userID, r.tmdbID, "movie", true)
		if e != nil {
			return nil, e
		}
		if media.Enabled && media.Movie {
			current, id, e := s.resolveRadarr(r.userID, r.instanceID)
			if e != nil {
				return nil, e
			}
			if current == nil || id != initialInstance {
				return nil, ErrArrInstanceForbidden
			}
			known := true
			out := &CreateResponse{Success: true, Status: StatusAvailable, Title: r.title, InstanceID: r.instanceID, StatusKnown: &known,
				Availability: &Availability{Status: StatusAvailable, StatusKnown: true, Progress: 1, Is4K: media.Is4K, Sources: media.Sources}, Message: "Already available on your media server."}
			if r.previewOnly {
				p, _, e := s.Quotas.Price(s.db, r.userID, []requestquota.Unit{movieUnit(r, 0, true)})
				out.QuotaPreview = p
				return out, e
			}
			return out, nil
		}
		if media.Enabled && !media.Known {
			return nil, ErrMediaAvailabilityUnknown
		}
		r.mediaCoverageRequired, r.mediaScope = media.Enabled, media.ScopeRevision
	}
	free, liveStatus := false, StatusRequested
	// An unavailable read can reserve a unit, but can never waive its charge.
	// Delivery retries this read before any write, recovering a lost response.
	if client != nil {
		if existing, e := client.GetMovieByTMDB(r.tmdbID); e == nil && existing != nil && existing.TmdbID == r.tmdbID {
			free = existing.HasFile || existing.Monitored
			if existing.HasFile {
				liveStatus = StatusAvailable
			}
			r.title = existing.Title
		}
	}
	var policy qualityProfilePolicy
	if !free && client != nil {
		policy, err = radarrProfilePolicies.read(s.db, r.userID, initialInstance)
		if err != nil {
			return nil, err
		}
		if len(policy) != 0 {
			if explicitProfile != 0 && !canChoose {
				return nil, errProfileNotAllowed
			}
			profiles, err := readLiveMovieProfiles(client)
			if err != nil {
				return nil, err
			}
			r.qualityProfileID, err = policy.choose(profiles, r.qualityProfileID, explicitProfile)
			if err != nil {
				return nil, err
			}
			r.movieProfilePinned = true
		}
	}
	tx, err := s.beginRequest(r.userID, r.authority)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if !free && client != nil {
		if err = policy.checkSnapshot(tx, r); err != nil {
			return nil, err
		}
	}
	var id int64
	dupGuard := "instance_id=?"
	if r.instanceIsUserDefault || r.instanceID == "" {
		dupGuard = "(instance_id=? OR instance_id IS NULL)"
	}
	err = tx.QueryRow(`SELECT id FROM request_log WHERE user_id=? AND media_type='movie' AND tmdb_id=? AND (status='pending' OR (? AND status!='denied')) AND `+dupGuard+` AND (COALESCE((SELECT mode FROM request_media_modes m WHERE m.request_id=request_log.id),'library_copy')=? OR (? AND NOT EXISTS(SELECT 1 FROM request_media_modes m WHERE m.request_id=request_log.id))) ORDER BY id DESC LIMIT 1`, r.userID, r.tmdbID, free, r.instanceID, normalizedRequestMode(r.requestMode), !r.mediaCoverageRequired).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	inserted := id == 0
	u := movieUnit(r, id, free)
	if !inserted {
		// Pre-upgrade intent is already accepted; no historical backfill.
		var items int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM request_quota_items WHERE request_id=?`, id).Scan(&items); err != nil {
			return nil, err
		}
		if items == 0 {
			u.Free = true
		}
	}
	preview, _, err := s.Quotas.Price(tx, r.userID, []requestquota.Unit{u})
	if err != nil {
		return nil, err
	}
	if r.previewOnly {
		return &CreateResponse{QuotaPreview: preview}, nil
	}
	if e := preview.Failure(); e != nil {
		return nil, e
	}
	if inserted {
		status, park, state := StatusPending, "delivery", "queued"
		if approval {
			park, state = "", "approval"
		}
		if free {
			status, park, state = liveStatus, "", "complete"
		}
		res, e := tx.Exec(`INSERT INTO request_log(user_id,tmdb_id,instance_id,media_type,title,status,quality_profile_id,movie_profile_pinned,park_reason) VALUES (?,?,?,'movie',?,?,?,?,?)`, r.userID, r.tmdbID, sqlNullStr(r.instanceID), r.title, status, sqlNullInt(r.qualityProfileID), r.movieProfilePinned, sqlNullStr(park))
		if e != nil {
			return nil, e
		}
		id, err = res.LastInsertId()
		if err != nil {
			return nil, err
		}
		if _, err = tx.Exec(`INSERT INTO request_media_modes(request_id,mode,requires_media_coverage,source_scope) VALUES (?,?,?,?)`, id, normalizedRequestMode(r.requestMode), r.mediaCoverageRequired, r.mediaScope); err != nil {
			return nil, err
		}
		code := ""
		if free {
			code = liveStatus
		}
		if _, err = tx.Exec(`INSERT INTO request_dispatch(request_id,format,state,code) VALUES (?,'',?,?)`, id, state, code); err != nil {
			return nil, err
		}
		if err = captureRequesterTag(tx, id); err != nil {
			return nil, err
		}
	} else {
		// Revisited legacy approvals retain their gate and pinned destination.
		if _, err = tx.Exec(`UPDATE request_log SET instance_id=COALESCE(instance_id,?) WHERE id=?`, sqlNullStr(r.instanceID), id); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(`INSERT INTO request_dispatch(request_id,format,state) VALUES (?,'','approval') ON CONFLICT(request_id,format) DO NOTHING`, id); err != nil {
			return nil, err
		}
	}
	u.RequestID = id
	if _, err = s.Quotas.Accept(tx, r.userID, []requestquota.Unit{u}); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.quotaChanged(r.userID)
	if inserted {
		s.notifyCreated(id, approval && !free)
		if approval && !free && s.notifier != nil {
			pending, _ := s.ListPending()
			s.notifier.NotifyAdmins("request_pending", map[string]interface{}{"request_id": id, "tmdb_id": r.tmdbID, "media_type": "movie", "title": r.title, "instance_id": r.instanceID, "pending_count": len(pending)})
		}
	}
	if !approval && !free {
		s.dispatchRequest(context.Background(), id)
		s.wakeDispatch()
	}
	return s.deliveryResponse(r.userID, []int64{id}, r.title, r.instanceID, nil)
}

func (s *Service) dispatchMovie(ctx context.Context, id int64, token string, r *resolvedRequest) {
	checkMedia := func() error {
		if r.requestMode != RequestModeMissing || !r.mediaCoverageRequired {
			return nil
		}
		media, err := s.mediaLookup(ctx, r.userID, r.tmdbID, "movie", true)
		if err != nil {
			return err
		}
		if r.mediaScope != "" && media.ScopeRevision != r.mediaScope {
			return ErrMediaAvailabilityUnknown
		}
		if media.Enabled && media.Movie {
			return errMovieCovered
		}
		if !media.Enabled || !media.Known {
			return ErrMediaAvailabilityUnknown
		}
		return nil
	}
	r.beforeMovieMutation = func(prepare func() error, checkProfile func(qualityProfilePolicy) error) error {
		if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), "movie", r.tmdbID); err != nil {
			return err
		}
		if err := checkMedia(); err != nil {
			return err
		}
		prepareErr := prepare()
		if _, err := s.deliveryInstance(r.userID, "movie", r.instanceID); err != nil {
			return err
		}
		if prepareErr != nil {
			return prepareErr
		}
		return s.startDeliveryChecked(ctx, id, "", token, func(tx *sql.Tx) error {
			current, err := radarrProfilePolicies.read(tx, r.userID, r.instanceID)
			if err != nil {
				return err
			}
			return checkProfile(current)
		})
	}
	if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), "movie", r.tmdbID); err != nil {
		s.finishDelivery(id, "", token, "attention", "access_unavailable", nil)
		return
	}
	if err := checkMedia(); err != nil {
		if errors.Is(err, errMovieCovered) {
			s.finishDelivery(id, "", token, "complete", StatusAvailable, nil)
		} else {
			s.finishDelivery(id, "", token, "retry", "media_library_unavailable", err)
		}
		return
	}
	status, title, err := s.addMovie(r)
	if err != nil {
		switch {
		case errors.Is(err, errMovieCovered):
			s.finishDelivery(id, "", token, "complete", StatusAvailable, nil)
		case errors.Is(err, errProfileNotAllowed):
			s.finishDelivery(id, "", token, "attention", movieProfileAttention, nil)
		case errors.Is(err, ErrArrInstanceForbidden), errors.Is(err, ErrArrInstanceInvalid), errors.Is(err, ErrTitleNotAvailable):
			s.finishDelivery(id, "", token, "attention", "access_unavailable", nil)
		default:
			s.finishDelivery(id, "", token, "retry", "library_unavailable", err)
		}
		return
	}
	if _, err = s.db.Exec(`UPDATE request_log SET title=? WHERE id=? AND status='pending'`, title, id); err != nil {
		return
	}
	s.finishDelivery(id, "", token, "complete", status, nil)
}

var errMovieCovered = errors.New("movie became available before delivery")

func (s *Service) reviveMovie(r *resolvedRequest, client *radarr.Client, existing *radarr.Movie) (string, string, error) {
	if existing.ID <= 0 {
		return "", "", errors.New("the existing Radarr movie has no native ID")
	}
	var profiles []QualityProfile
	var liveProfileID int
	prepare := func() error {
		// Fetch the exact record last, as the profile or file can change even
		// while Radarr is serving the profile list or accepting the monitor.
		var profileErr error
		profiles, profileErr = readLiveMovieProfiles(client)
		movie, err := client.GetMovie(existing.ID)
		if err != nil {
			return err
		}
		if movie.ID != existing.ID || movie.TmdbID != r.tmdbID {
			return errors.New("the existing Radarr movie changed identity")
		}
		if movie.HasFile {
			return errMovieCovered
		}
		liveProfileID = movie.QualityProfileID
		return profileErr
	}
	validate := func(policy qualityProfilePolicy) error {
		if err := policy.validate(profiles, liveProfileID); err != nil {
			return err
		}
		if r.movieProfilePinned || len(policy) != 0 {
			return policy.validate(profiles, r.qualityProfileID)
		}
		return nil
	}
	check := func() error {
		if r.beforeMovieMutation != nil {
			return r.beforeMovieMutation(prepare, validate)
		}
		if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), "movie", r.tmdbID); err != nil {
			return err
		}
		prepareErr := prepare()
		if _, err := s.deliveryInstance(r.userID, "movie", r.instanceID); err != nil {
			return err
		}
		if prepareErr != nil {
			return prepareErr
		}
		policy, err := radarrProfilePolicies.read(s.db, r.userID, r.instanceID)
		if err != nil {
			return err
		}
		return validate(policy)
	}
	var guardErr error
	guarded := client.WithMutationGuard(func() error {
		guardErr = check()
		return guardErr
	})
	ids := []int{existing.ID}
	if err := guarded.SetMoviesMonitored(ids, true); err == nil {
		// The search itself is best effort after monitoring. Its guard is not.
		_ = guarded.TriggerMoviesSearch(ids)
	} else if guardErr == nil {
		return "", "", fmt.Errorf("monitor movie failed: %w", err)
	}
	if errors.Is(guardErr, errMovieCovered) {
		return StatusAvailable, existing.Title, nil
	}
	if guardErr != nil {
		return "", "", guardErr
	}
	r.newWork = true
	return StatusRequested, existing.Title, nil
}

func (s *Service) migrateMovieApproval(id int64, r *resolvedRequest) error {
	_, instanceID, err := s.resolveRadarr(r.userID, r.instanceID)
	if err != nil {
		return err
	}
	if instanceID == "" {
		return fmt.Errorf("radarr is not configured")
	}
	tx, err := requestquota.Begin(s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`UPDATE request_log SET instance_id=? WHERE id=? AND status='pending' AND park_reason IS NULL`, instanceID, id); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO request_dispatch(request_id,format,state) SELECT id,'','approval' FROM request_log WHERE id=? AND status='pending' AND park_reason IS NULL ON CONFLICT(request_id,format) DO NOTHING`, id); err != nil {
		return err
	}
	return tx.Commit()
}
