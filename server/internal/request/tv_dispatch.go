package request

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

// TVRequestTarget is persisted before the first Sonarr mutation. SourceSeasons
// are the user's selection; TargetSeasons are a snapshot, never retranslated.
type TVRequestTarget struct {
	EpisodeIntent         string             `json:"episode_intent,omitempty"`
	MediaCoverageRequired bool               `json:"requires_media_coverage,omitempty"`
	MediaScope            string             `json:"media_scope,omitempty"`
	RequestMode           string             `json:"request_mode,omitempty"`
	ExplicitMissing       bool               `json:"explicit_missing,omitempty"`
	Episodes              []CanonicalEpisode `json:"episodes,omitempty"`
	ExcludedEpisodes      []string           `json:"excluded_episodes,omitempty"`
	freeSeasons           map[int]bool
	noOpStatus            string
	destinationConfig     destinationConfig
	nativeID              int
	nativeLocation        *sonarr.SeriesLocation
	Match                 TVMatch `json:"match"`
	SourceSeasons         []int   `json:"source_seasons"`
	TargetSeasons         []int   `json:"target_seasons"`
	Pilot                 bool    `json:"pilot"`
}

func (t *TVRequestTarget) allFree() bool {
	for _, n := range t.SourceSeasons {
		if !t.freeSeasons[n] {
			return false
		}
	}
	return true
}

func (s *Service) prepareTVTarget(r *resolvedRequest) (*TVRequestTarget, error) {
	cfg, client, err := s.tvDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, ErrArrInstanceInvalid
	}
	m, err := s.resolveTVMatch(client, r.tmdbID)
	if err != nil {
		return nil, err
	}
	target, err := client.LookupByTVDB(m.TVDBID)
	if err != nil {
		return nil, tvMatchFailure("tv_metadata_unavailable")
	}
	all := make([]int, 0, len(m.SeasonMap))
	for n := range m.SeasonMap {
		all = append(all, n)
	}
	sort.Ints(all)
	if err = validateTVSeasons(m.SeasonMap, all, target.Seasons); err != nil {
		return nil, err
	}
	selected := r.seasonNumbers
	pilot := len(selected) == 0 && r.seasonScope == SeasonScopePilot
	if len(selected) == 0 {
		selected = all
		switch r.seasonScope {
		case SeasonScopeFirst, SeasonScopePilot:
			selected = all[:1]
		case SeasonScopeLatest:
			selected = all[len(all)-1:]
		}
	}
	out := &TVRequestTarget{RequestMode: r.requestMode, ExplicitMissing: r.explicitMissingTV, Match: *m, SourceSeasons: append([]int(nil), selected...), Pilot: pilot, destinationConfig: cfg}
	if r.tvLibraryScope != nil {
		out.Pilot = r.tvLibraryScope.pilot
	}
	out.Match.TargetTitle = target.Title
	for _, n := range selected {
		dest := m.SeasonMap[n]
		if n <= 0 || dest <= 0 {
			return nil, tvMatchFailure("tv_seasons_unmapped")
		}
		out.TargetSeasons = append(out.TargetSeasons, dest)
	}
	r.tvdbID, r.title = m.TVDBID, m.Title
	location, err := readDestinationSeries(client, m.TVDBID)
	if err != nil {
		return nil, err
	}
	var existing *sonarr.Series
	if location != nil {
		existing, out.nativeID = &location.Series, location.ID
		out.nativeLocation = location
	}
	if proof := r.tvLibraryScope; proof != nil {
		if existing == nil || existing.ID != proof.seriesID || m.Revision != proof.revision ||
			encodeSeasonNumbers(normalizeSeasonNumbers(out.TargetSeasons)) != encodeSeasonNumbers(proof.targetSeasons) {
			return nil, ErrTVMatchStale
		}
		// An edit to ANOTHER source can introduce an overlap without changing
		// this source's revision. Recheck ownership during request preparation.
		_, candidates, err := s.importTVMatches(existing)
		if err != nil {
			return nil, err
		}
		for _, target := range out.TargetSeasons {
			owners := 0
			for _, candidate := range candidates {
				for _, n := range candidate.SeasonMap {
					if n == target {
						if candidate.TmdbID != m.TmdbID {
							return nil, ErrTVMatchStale
						}
						owners++
					}
				}
			}
			if owners != 1 {
				return nil, ErrTVMatchStale
			}
		}
	}
	r.newWork = existing == nil || !existing.Monitored
	if existing != nil {
		for _, n := range out.TargetSeasons {
			for _, season := range existing.Seasons {
				if season.SeasonNumber == n && !season.Monitored {
					r.newWork = true
				}
			}
		}
		out.freeSeasons, out.noOpStatus, err = tvNoOpSeasons(client, existing, out)
		if err != nil {
			return nil, err
		}
	}
	if r.requestMode == RequestModeMissing && s.mediaAvailability != nil && (r.newSubmission || r.mediaCoverageRequired) {
		if err := s.prepareMissingTV(r, out, existing); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Fully monitored includes episode flags: a monitored season containing an
// unmonitored missing episode still needs new work. Specials are never priced.
func tvNoOpSeasons(client *sonarr.Client, series *sonarr.Series, target *TVRequestTarget) (map[int]bool, string, error) {
	free := map[int]bool{}
	allAvailable := true
	for i, n := range target.TargetSeasons {
		source := target.SourceSeasons[i]
		if !target.Pilot && seasonHasAllFiles(series, n) {
			free[source] = true
			continue
		}
		episodes, err := client.GetEpisodes(series.ID, n)
		if err != nil {
			return nil, "", err
		}
		if target.Pilot {
			for _, ep := range episodes {
				if ep.SeasonNumber == n && ep.EpisodeNumber == 1 {
					free[source] = ep.HasFile || (series.Monitored && ep.Monitored)
					allAvailable = allAvailable && ep.HasFile
				}
			}
			continue
		}
		monitored := false
		for _, season := range series.Seasons {
			if season.SeasonNumber == n {
				monitored = series.Monitored && season.Monitored
			}
		}
		for _, ep := range episodes {
			if ep.SeasonNumber == n && !ep.Monitored && !ep.HasFile {
				monitored = false
			}
		}
		free[source] = monitored
		allAvailable = false
	}
	status := StatusRequested
	if allAvailable && len(free) == len(target.SourceSeasons) {
		status = StatusAvailable
	}
	return free, status, nil
}

func (s *Service) loadTVTarget(id int64) (*TVRequestTarget, string, int, error) {
	var raw, phase string
	var seriesID int
	if err := s.db.QueryRow(`SELECT snapshot,phase,series_id FROM request_tv_targets WHERE request_id=?`, id).Scan(&raw, &phase, &seriesID); err != nil {
		return nil, "", 0, err
	}
	var target TVRequestTarget
	if err := json.Unmarshal([]byte(raw), &target); err != nil {
		return nil, "", 0, err
	}
	return &target, phase, seriesID, nil
}

func (s *Service) createTVRequest(r *resolvedRequest, approval bool, explicitProfile int, canChoose bool, selection destinationSelection) (*CreateResponse, error) {
	if !approval && !r.previewOnly {
		// Different source titles can share one Sonarr parent (for example,
		// bundled stories). Finish an inline add before the next intake on
		// this instance decides whether the parent is new or already exists.
		lock := s.bookLock("tv-intake:" + r.instanceID)
		lock.Lock()
		defer lock.Unlock()
	}
	policy, err := sonarrProfilePolicies.read(s.db, r.userID, r.instanceID)
	if err != nil {
		return nil, err
	}
	target, err := s.prepareTVTarget(r)
	if err != nil {
		return nil, err
	}
	if (len(policy) != 0 && !target.allFree()) || (r.isMissingTV() && explicitProfile != 0) {
		if explicitProfile != 0 && !canChoose {
			return nil, errProfileNotAllowed
		}
		client, _, err := s.resolveSonarr(r.userID, r.instanceID)
		if err != nil {
			return nil, err
		}
		profiles, err := readLiveTVProfiles(client)
		if err != nil {
			return nil, err
		}
		r.qualityProfileID, err = policy.choose(profiles, r.qualityProfileID, explicitProfile)
		if err != nil {
			return nil, err
		}
		r.tvProfilePinned = true
	}
	if err := s.chooseTVIntakeDestination(r, target, selection); err != nil {
		return nil, err
	}
	notifyNew := s.isNewSubmission(r)
	id, inserted, err := s.saveTVDelivery(r, target, approval, 0, 0, policy, selection)
	if err != nil {
		return nil, err
	}
	if r.previewOnly {
		return &CreateResponse{QuotaPreview: r.quotaPreview}, nil
	}
	if inserted {
		if err = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_dispatch WHERE request_id=? AND state='approval')`, id).Scan(&approval); err != nil {
			return nil, err
		}
	}
	if inserted && notifyNew {
		s.notifyCreated(id, approval)
	}
	if inserted && approval && s.notifier != nil {
		s.notifier.NotifyAdmins("request_pending", map[string]interface{}{"request_id": id, "tmdb_id": r.tmdbID, "media_type": "tv", "title": r.title, "instance_id": r.instanceID})
	}
	if !approval {
		s.dispatchRequest(context.Background(), id)
		s.wakeDispatch()
	}
	return s.tvDeliveryResponse(r.userID, id)
}

func (s *Service) saveTVDelivery(r *resolvedRequest, target *TVRequestTarget, approval bool, repairOf, adminID int64, policy qualityProfilePolicy, selection destinationSelection) (int64, bool, error) {
	raw, err := json.Marshal(target)
	if err != nil {
		return 0, false, err
	}
	tx, err := s.beginRequest(r.userID, r.authority)
	if errors.Is(err, errRequestAuthorityChanged) {
		return 0, false, errDestinationChanged
	}
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	if r.tvDestination == nil {
		return 0, false, errDestinationMissing
	}
	if err := checkDestinationAssignment(tx, r.userID, r.instanceID, tvDestinationService); err != nil {
		return 0, false, err
	}
	if err := target.destinationConfig.check(tx, r.userID); err != nil {
		return 0, false, err
	}
	if err := checkTVMatchRevision(tx, target.Match); err != nil {
		return 0, false, err
	}
	if err = policy.checkSnapshot(tx, r); err != nil {
		return 0, false, err
	}
	var id int64
	if repairOf > 0 {
		err = tx.QueryRow(`SELECT request_id FROM request_tv_targets WHERE repair_of=?`, repairOf).Scan(&id)
	} else {
		err = tx.QueryRow(`SELECT r.id FROM request_log r JOIN request_tv_targets t ON t.request_id=r.id WHERE r.user_id=? AND r.tmdb_id=? AND r.media_type='tv' AND r.instance_id=? AND ((r.status='pending' AND NOT EXISTS(SELECT 1 FROM request_tv_follows f WHERE f.request_id=r.id AND f.state='paused')) OR EXISTS(SELECT 1 FROM request_tv_follows f WHERE f.request_id=r.id AND f.state='active')) AND json_extract(t.snapshot,'$.source_seasons')=? AND json_extract(t.snapshot,'$.target_seasons')=? AND json_extract(t.snapshot,'$.pilot')=? AND json_extract(t.snapshot,'$.match.revision')=? AND json_extract(t.snapshot,'$.match.tvdb_id')=? AND COALESCE(json_extract(t.snapshot,'$.request_mode'),'')=? AND COALESCE(json_extract(t.snapshot,'$.episode_intent'),'')=? AND COALESCE(json_extract(t.snapshot,'$.media_scope'),'')=? ORDER BY r.id DESC LIMIT 1`, r.userID, r.tmdbID, r.instanceID, encodeSeasonNumbers(target.SourceSeasons), encodeSeasonNumbers(target.TargetSeasons), target.Pilot, target.Match.Revision, target.Match.TVDBID, target.RequestMode, target.EpisodeIntent, target.MediaScope).Scan(&id)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	if repairOf == 0 && id != 0 {
		saved, err := loadDestination(tx, id)
		if err != nil {
			return 0, false, err
		}
		var status, phase string
		var boundID int
		if err := tx.QueryRow(`SELECT r.status,t.phase,t.series_id FROM request_log r JOIN request_tv_targets t ON t.request_id=r.id WHERE r.id=?`,
			id).Scan(&status, &phase, &boundID); err != nil {
			return 0, false, err
		}
		existingFollow := status != StatusPending && target.nativeID > 0 && !selection.supplied()
		// A repeat of already accepted work may find the parent created by
		// its own add. Keep the original decision, scope and quota.
		parent := target.nativeLocation
		sameAdd := !selection.supplied() && saved != nil && saved.NativeID == 0 && parent != nil &&
			saved.InstanceID == r.instanceID && saved.Generation == target.destinationConfig.Generation &&
			((boundID > 0 && parent.ID == boundID) ||
				(boundID == 0 && (phase == "adding" || phase == "awaiting_metadata") && titleAtRoot(parent.Path, parent.RootFolderPath, saved.Effective)))
		if !existingFollow && !sameAdd && !sameDestinationSubmission(saved, r.tvDestination, selection) {
			return 0, false, errDestinationChanged
		}
	}
	preview, _, err := s.Quotas.Price(tx, r.userID, s.tvUnits(r, target, id))
	if err != nil {
		return 0, false, err
	}
	preview.Seasons = target.SourceSeasons
	if r.previewOnly {
		r.quotaPreview = preview
		return id, false, nil
	}
	if id != 0 {
		return id, false, nil
	}
	if repairOf == 0 {
		if e := preview.Failure(); e != nil {
			return 0, false, e
		}
	}
	if repairOf > 0 {
		if err := destinationAdmin(tx, adminID); err != nil {
			return 0, false, err
		}
		if err := checkSavedDestination(tx, repairOf, r.tvPreviousDestination); err != nil {
			return 0, false, err
		}
		var allowed int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM request_log WHERE id=? AND user_id=? AND media_type='tv' AND tmdb_id=? AND instance_id=? AND status!='denied' AND COALESCE(season_scope,'')=? AND COALESCE(quality_profile_id,0)=?`, repairOf, r.userID, r.tmdbID, r.instanceID, r.seasonScope, r.qualityProfileID).Scan(&allowed); err != nil {
			return 0, false, err
		}
		if allowed != 1 {
			return 0, false, ErrTVMatchStale
		}
	}
	state, park := "queued", "delivery"
	if approval {
		state, park = "approval", ""
	}
	allFree := target.allFree()
	if allFree {
		state, park = "complete", ""
	}
	res, err := tx.Exec(`INSERT INTO request_log(user_id,tmdb_id,tvdb_id,instance_id,media_type,title,status,season_scope,quality_profile_id,tv_profile_pinned,park_reason) VALUES (?,?,?,?,'tv',?,'pending',?,?,?,?)`, r.userID, r.tmdbID, target.Match.TVDBID, r.instanceID, r.title, sqlNullStr(r.seasonScope), sqlNullInt(r.qualityProfileID), r.tvProfilePinned, sqlNullStr(park))
	if err != nil {
		return 0, false, err
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, false, err
	}
	if err := storeDestination(tx, id, r.tvDestination); err != nil {
		return 0, false, err
	}
	var repair, actor any
	if repairOf > 0 {
		repair, actor = repairOf, adminID
	}
	if _, err = tx.Exec(`INSERT INTO request_tv_targets(request_id,snapshot,repair_of,repaired_by) VALUES (?,?,?,?)`, id, string(raw), repair, actor); err != nil {
		return 0, false, err
	}
	if target.RequestMode == RequestModeMissing && target.MediaCoverageRequired && !allFree {
		if err = saveTVFollow(tx, id, target); err != nil {
			return 0, false, err
		}
	}
	if _, err = tx.Exec(`INSERT INTO request_dispatch(request_id,format,state) VALUES (?,'',?)`, id, state); err != nil {
		return 0, false, err
	}
	if err = captureRequesterTag(tx, id); err != nil {
		return 0, false, err
	}
	if allFree {
		if _, err = tx.Exec(`UPDATE request_log SET status=? WHERE id=?`, target.noOpStatus, id); err != nil {
			return 0, false, err
		}
		if _, err = tx.Exec(`UPDATE request_dispatch SET code=? WHERE request_id=?`, target.noOpStatus, id); err != nil {
			return 0, false, err
		}
	}
	if repairOf == 0 {
		if _, err = s.Quotas.Accept(tx, r.userID, s.tvUnits(r, target, id)); err != nil {
			return 0, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, false, err
	}
	s.quotaChanged(r.userID)
	return id, true, nil
}

func (s *Service) tvDeliveryResponse(userID, id int64) (*CreateResponse, error) {
	r, _, err := s.loadRequest(id)
	if err != nil {
		return nil, err
	}
	out, err := s.deliveryResponse(userID, []int64{id}, r.title, r.instanceID, nil)
	if err != nil {
		return nil, err
	}
	if target, _, seriesID, e := s.loadTVTarget(id); e == nil {
		out.Match = &target.Match
		out.Match.SeriesID = seriesID
	}
	out.Following, _ = s.tvFollowing(userID, r.tmdbID, r.instanceID)
	projection := &StatusResponse{Status: out.Status, StatusKnown: out.StatusKnown, Match: out.Match}
	if e := s.attachMediaAvailability(context.Background(), userID, r.tmdbID, "tv", r.instanceID, projection); e == nil {
		out.Availability = projection.Availability
	} else if errors.Is(e, ErrContentPolicyUnavailable) || errors.Is(e, ErrTitleNotAvailable) {
		return nil, e
	}
	return out, nil
}

// dispatchTV runs inside the existing job/instance lease and heartbeat. Every
// mutation rechecks current access, policy, revision and lease ownership.
func (s *Service) dispatchTV(ctx context.Context, id int64, token string, r *resolvedRequest) {
	s.tvMatchMu.Lock()
	defer s.tvMatchMu.Unlock()
	target, phase, boundID, err := s.loadTVTarget(id)
	if err != nil {
		s.finishDelivery(id, "", token, "attention", "tv_target_missing", nil)
		return
	}
	authority, err := requestAuthority(s.db, r.userID)
	if err != nil {
		s.finishDelivery(id, "", token, "attention", "access_unavailable", nil)
		return
	}
	cfg, client, err := s.tvDestinationInstance(r)
	if err != nil || client == nil {
		s.finishDelivery(id, "", token, "attention", "access_unavailable", nil)
		return
	}
	guard := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := checkDestinationAuthority(s.db, r, authority, tvDestinationService); err != nil {
			return err
		}
		if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), "tv", r.tmdbID); err != nil {
			return err
		}
		var held int
		now := time.Now().Unix()
		if s.db.QueryRow(`SELECT COUNT(*) FROM request_dispatch d JOIN request_log r ON r.id=d.request_id JOIN request_dispatch_locks l ON l.instance_id=r.instance_id AND l.lease_token=d.lease_token WHERE d.request_id=? AND d.lease_token=? AND d.state='processing' AND r.status='pending' AND r.park_reason='delivery' AND d.lease_until>? AND l.lease_until>?`, id, token, now, now).Scan(&held) != nil || held != 1 {
			return errors.New("delivery lease no longer held")
		}
		current, err := s.resolveTVMatch(client, r.tmdbID)
		if err != nil {
			return err
		}
		if current.Revision != target.Match.Revision {
			return ErrTVMatchStale
		}
		return nil
	}
	fail := func(err error) {
		state, code := tvDestinationFailure(err)
		var matchErr *tvMatchError
		if errors.Is(err, errProfileNotAllowed) {
			state, code = "attention", tvProfileAttention
		} else if errors.Is(err, ErrTVMatchStale) {
			state, code = "attention", "tv_match_changed"
		} else if errors.As(err, &matchErr) {
			code = matchErr.code
			if code != "tv_metadata_unavailable" {
				state = "attention"
			}
		}
		s.finishDelivery(id, "", token, state, code, err)
	}
	policy, err := sonarrProfilePolicies.read(s.db, r.userID, r.instanceID)
	if err != nil {
		fail(err)
		return
	}
	blocked, err := s.reviewTVProfile(r, policy, 0)
	if err != nil {
		fail(err)
		return
	}
	if blocked != "" {
		s.finishDelivery(id, "", token, "attention", blocked, nil)
		return
	}
	missing := target.RequestMode == RequestModeMissing && target.MediaCoverageRequired
	if err = guard(); err != nil {
		fail(err)
		return
	}
	plan, err := s.prepareTVDeliveryDestination(id, r, cfg, client, target, phase, boundID)
	if err != nil {
		fail(err)
		return
	}
	if err := s.bindTVDeliveryDestination(ctx, id, token, r, authority, plan); err != nil {
		fail(err)
		return
	}
	if plan.existing != nil && plan.saved.NativeID == 0 && !missing && !target.Pilot {
		// A verified parent at the pinned root proves the ordinary add landed.
		// Sonarr owns the original add's season flags and search.
		if _, err := s.db.Exec(`UPDATE request_tv_targets SET phase='complete' WHERE request_id=?`, id); err != nil {
			fail(err)
			return
		}
		s.finishDelivery(id, "", token, "complete", StatusRequested, nil)
		return
	}
	liveClient := client
	guardMutation := func(add *sonarr.AddSeriesRequest, seriesID int) error {
		if err := guard(); err != nil {
			return err
		}
		var addProfile int
		if add != nil {
			if plan.existing != nil || add.RootFolderPath != plan.saved.Effective.Path || add.TvdbID != target.Match.TVDBID {
				return errDestinationChanged
			}
			addProfile = add.QualityProfileID
		}
		current, err := sonarrProfilePolicies.read(s.db, r.userID, r.instanceID)
		if err != nil {
			return err
		}
		if err = checkTVMutationProfile(liveClient, r, current, addProfile, seriesID); err != nil {
			return err
		}
		native, err := readDestinationSeries(liveClient, target.Match.TVDBID)
		if err != nil {
			return err
		}
		if add != nil {
			if native != nil {
				return errDestinationChanged
			}
			roots, err := readTVRoots(liveClient)
			if err != nil {
				return err
			}
			if err := plan.config.checkRoot(*plan.saved, roots); err != nil {
				return err
			}
		} else if plan.existing == nil || seriesID != plan.existing.ID || !plan.existing.SameLocation(native) {
			return errDestinationChanged
		}
		return s.startDeliveryChecked(ctx, id, "", token, func(tx *sql.Tx) error {
			if err := checkDestinationAuthority(tx, r, authority, tvDestinationService); err != nil {
				return err
			}
			if err := plan.check(tx, id, r.userID); err != nil {
				return err
			}
			if err := checkTVProfileSnapshot(tx, id, r); err != nil {
				return err
			}
			if err := current.checkSnapshot(tx, r); err != nil {
				return err
			}
			if add != nil {
				// The add marker belongs to the same transaction as the final
				// guard so a rejected write can retry without an uncertain add.
				if _, err := tx.Exec(`UPDATE request_tv_targets SET phase='adding' WHERE request_id=?`, id); err != nil {
					return err
				}
				if missing {
					_, err := tx.Exec(`UPDATE request_tv_follows SET series_owned=1 WHERE request_id=?`, id)
					return err
				}
			}
			return nil
		})
	}
	if plan.existing != nil {
		client = client.WithSeriesLocation(plan.existing)
	}
	if missing {
		s.dispatchMissingTV(ctx, id, token, r, target, client, plan, policy, guard, guardMutation, fail)
		return
	}
	var add *sonarr.AddSeriesRequest
	client = client.WithMutationGuard(func() error { return guardMutation(add, plan.boundID) })
	if plan.existing == nil {
		lookup, e := client.LookupByTVDB(target.Match.TVDBID)
		if e != nil {
			fail(e)
			return
		}
		all := make([]int, 0, len(target.Match.SeasonMap))
		for n := range target.Match.SeasonMap {
			all = append(all, n)
		}
		if e = validateTVSeasons(target.Match.SeasonMap, all, lookup.Seasons); e != nil {
			fail(e)
			return
		}
		profile, e := tvAddProfile(client, r, policy)
		if errors.Is(e, errNoTVProfiles) {
			s.finishDelivery(id, "", token, "attention", "service_unavailable", nil)
			return
		}
		if e != nil {
			fail(e)
			return
		}
		add = &sonarr.AddSeriesRequest{Title: lookup.Title, TvdbID: target.Match.TVDBID, Year: lookup.Year, QualityProfileID: profile, RootFolderPath: plan.saved.Effective.Path, SeasonFolder: true, MonitorNewItems: "none", Monitored: !target.Pilot}
		if target.Pilot {
			add.Seasons = seasonSelection(lookup.Seasons, nil)
			add.AddOptions.Monitor = "none"
		} else {
			add.Seasons = seasonSelection(lookup.Seasons, target.TargetSeasons)
			add.AddOptions.SearchForMissingEpisodes = true
		}
		added, err := client.AddSeries(add)
		if err != nil {
			fail(err)
			return
		}
		if !target.Pilot {
			// Sonarr owns applying the explicit flags and its post-refresh search.
			var nativeID int
			if added != nil && titleAtRoot(added.Path, added.RootFolderPath, plan.saved.Effective) {
				nativeID = added.ID
			}
			if _, err = s.db.Exec(`UPDATE request_tv_targets SET phase='complete',series_id=? WHERE request_id=?`, nativeID, id); err != nil {
				fail(err)
				return
			}
			s.finishDelivery(id, "", token, "complete", StatusRequested, nil)
			return
		}
		_, err = s.db.Exec(`UPDATE request_tv_targets SET phase='awaiting_metadata' WHERE request_id=?`, id)
		if err != nil {
			fail(err)
			return
		}
		s.finishDelivery(id, "", token, "retry", "tv_metadata_refresh", nil)
		return
	}
	series := &plan.existing.Series
	// Applies to every existing parent, including one another story just added.
	// A second request cannot race Sonarr's first post-add monitoring pass.
	if raw := strings.TrimSpace(string(series.AddOptions)); raw != "" && raw != "null" {
		s.finishDelivery(id, "", token, "retry", "tv_metadata_refresh", nil)
		return
	}
	known := map[int]bool{}
	for _, season := range series.Seasons {
		known[season.SeasonNumber] = true
	}
	for _, n := range target.TargetSeasons {
		if !known[n] {
			fail(tvMatchFailure("tv_seasons_unmapped"))
			return
		}
	}
	free, noOpStatus, err := tvNoOpSeasons(client, series, target)
	if err != nil {
		fail(err)
		return
	}
	tx, err := requestquota.Begin(s.db)
	if err != nil {
		fail(err)
		return
	}
	remainingSource, remainingTarget := []int{}, []int{}
	for i, n := range target.SourceSeasons {
		if free[n] {
			if err = s.Quotas.Release(tx, id, 0, "", fmt.Sprintf("%d:%d", r.tmdbID, n), "no_op"); err != nil {
				tx.Rollback()
				fail(err)
				return
			}
		} else {
			remainingSource = append(remainingSource, n)
			remainingTarget = append(remainingTarget, target.TargetSeasons[i])
		}
	}
	if err = tx.Commit(); err != nil {
		fail(err)
		return
	}
	if len(remainingSource) == 0 {
		s.finishDelivery(id, "", token, "complete", noOpStatus, nil)
		return
	}
	target.SourceSeasons, target.TargetSeasons = remainingSource, remainingTarget
	if target.Pilot {
		episodes, e := client.GetEpisodes(series.ID, target.TargetSeasons[0])
		if e != nil {
			fail(e)
			return
		}
		var pilot *sonarr.Episode
		for i := range episodes {
			if episodes[i].SeasonNumber == target.TargetSeasons[0] && episodes[i].EpisodeNumber == 1 {
				if pilot != nil {
					fail(tvMatchFailure("tv_match_ambiguous"))
					return
				}
				pilot = &episodes[i]
			}
		}
		if pilot == nil {
			s.finishDelivery(id, "", token, "retry", "tv_pilot_unavailable", nil)
			return
		}
		if !pilot.HasFile {
			if err = guard(); err != nil {
				fail(err)
				return
			}
			if !series.Monitored {
				if err = client.UpdateSeriesMonitoring(series.ID, true, nil); err != nil {
					fail(err)
					return
				}
			}
			if err = guard(); err != nil {
				fail(err)
				return
			}
			if !pilot.Monitored {
				if err = client.SetEpisodesMonitored([]int{pilot.ID}, true); err != nil {
					fail(err)
					return
				}
			}
			if err = guard(); err != nil {
				fail(err)
				return
			}
			if err = client.TriggerEpisodeSearch([]int{pilot.ID}); err != nil {
				fail(err)
				return
			}
		}
	} else {
		complete := true
		for _, n := range target.TargetSeasons {
			complete = complete && seasonHasAllFiles(series, n)
		}
		if complete {
			s.finishDelivery(id, "", token, "complete", StatusAvailable, nil)
			return
		}
		// Only chosen flags are sent; the client patches fresh full JSON. Every
		// unrelated season, episode, file and setting retains its current value.
		flags := map[int]bool{}
		for _, n := range target.TargetSeasons {
			flags[n] = true
		}
		if err = guard(); err != nil {
			fail(err)
			return
		}
		if err = client.UpdateSeriesMonitoring(series.ID, true, flags); err != nil {
			fail(err)
			return
		}
		for _, n := range target.TargetSeasons {
			episodes, e := client.GetEpisodes(series.ID, n)
			if e != nil {
				fail(e)
				return
			}
			ids := []int{}
			for _, ep := range episodes {
				if ep.SeasonNumber != n {
					fail(tvMatchFailure("tv_match_ambiguous"))
					return
				}
				if !ep.Monitored {
					ids = append(ids, ep.ID)
				}
			}
			if err = guard(); err != nil {
				fail(err)
				return
			}
			if err = client.SetEpisodesMonitored(ids, true); err != nil {
				fail(err)
				return
			}
			if err = guard(); err != nil {
				fail(err)
				return
			}
			if err = client.TriggerSeasonSearch(series.ID, n); err != nil {
				fail(err)
				return
			}
		}
	}
	if _, err = s.db.Exec(`UPDATE request_tv_targets SET phase='complete' WHERE request_id=?`, id); err != nil {
		fail(err)
		return
	}
	s.finishDelivery(id, "", token, "complete", StatusRequested, nil)
}
