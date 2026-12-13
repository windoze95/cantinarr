package request

import (
	"context"
	"errors"

	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

const tvDestinationService = "sonarr"

var (
	errTVAddUncertain   = &destinationError{409, "tv_add_uncertain", "The series add could not be confirmed. Check Sonarr before retrying."}
	errTVAwaitingParent = &destinationError{503, "tv_metadata_refresh", "The library is still preparing the added series."}
)

func (s *Service) tvDestinationClient(cfg destinationConfig) (*sonarr.Client, error) {
	if s.registry == nil {
		return nil, ErrArrInstanceInvalid
	}
	client, err := s.registry.FreshSonarrClient(cfg.InstanceID)
	if err != nil {
		return nil, ErrArrInstanceInvalid
	}
	if err := cfg.checkGeneration(s.db); err != nil {
		return nil, err
	}
	return client, nil
}

func (s *Service) tvDestinationInstance(r *resolvedRequest) (destinationConfig, *sonarr.Client, error) {
	cfg, err := s.destinationInstance(r, tvDestinationService)
	if err != nil {
		return cfg, nil, err
	}
	client, err := s.tvDestinationClient(cfg)
	return cfg, client, err
}

func readTVRoots(client *sonarr.Client) ([]destinationRoot, error) {
	live, err := client.GetRootFolders()
	if err != nil || live == nil {
		return nil, errDestinationUnreadable
	}
	roots := make([]destinationRoot, len(live))
	for i, root := range live {
		roots[i] = destinationRoot(root)
	}
	if !validDestinationCatalog(roots) {
		return nil, errDestinationUnreadable
	}
	return roots, nil
}

func (s *Service) destinationRoots(cfg destinationConfig) ([]destinationRoot, error) {
	if cfg.Service == tvDestinationService {
		client, err := s.tvDestinationClient(cfg)
		if err != nil {
			return nil, err
		}
		return readTVRoots(client)
	}
	client, err := s.movieDestinationClient(cfg)
	if err != nil {
		return nil, err
	}
	return readMovieRoots(client)
}

func readDestinationSeries(client *sonarr.Client, tvdbID int) (*sonarr.SeriesLocation, error) {
	series, err := client.GetSeriesLocationByTVDB(tvdbID)
	if err != nil {
		return nil, errDestinationUnreadable
	}
	return series, nil
}

func (s *Service) tvRequestOptions(userID int64, instanceID string, tmdbID int) (*DestinationOptions, error) {
	r := &resolvedRequest{userID: userID, instanceID: instanceID, tmdbID: tmdbID}
	authority, err := requestAuthority(s.db, userID)
	if err != nil {
		return nil, err
	}
	if err := s.checkContentPolicy(userID, s.userIsAdmin(userID), "tv", tmdbID); err != nil {
		return nil, err
	}
	cfg, client, err := s.tvDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	match, err := s.resolveTVMatch(client, tmdbID)
	if err != nil {
		return nil, err
	}
	series, err := readDestinationSeries(client, match.TVDBID)
	if err != nil {
		return nil, err
	}
	view := DestinationOptions{Supported: true, InstanceID: instanceID, Choices: []DestinationOption{}}
	if series == nil {
		cfg, err = cfg.loadPolicy(s.db, userID)
		if err != nil {
			return nil, err
		}
		roots, err := readTVRoots(client)
		if err != nil {
			return nil, err
		}
		view, _, _ = cfg.intakeOptions(r, roots, match.Revision)
	} else {
		view.ExistingTitleRevision = cfg.existingTitleRevision(r, series.ID, match.Revision)
	}
	if err := s.checkDestinationRead(r, authority, cfg); err != nil {
		return nil, err
	}
	return &view, nil
}

func (s *Service) chooseTVIntakeDestination(r *resolvedRequest, target *TVRequestTarget, selection destinationSelection) error {
	cfg := target.destinationConfig
	if err := cfg.checkExistingTitle(r, target.nativeID, target.Match.Revision); err != nil {
		return err
	}
	if target.nativeID > 0 {
		if selection.supplied() {
			return errDestinationExisting
		}
		r.tvDestination = &savedDestination{InstanceID: cfg.InstanceID, Generation: cfg.Generation, NativeID: target.nativeID}
		return nil
	}
	cfg, err := cfg.loadPolicy(s.db, r.userID)
	if err != nil {
		return err
	}
	client, err := s.tvDestinationClient(cfg)
	if err != nil {
		return err
	}
	roots, err := readTVRoots(client)
	if err != nil {
		return err
	}
	r.tvDestination, err = cfg.chooseDestination(r, selection, roots, "automatic", target.Match.Revision)
	target.destinationConfig = cfg
	return err
}

func (s *Service) reviewTVDestination(id int64, r *resolvedRequest, target *TVRequestTarget) (*destinationReview, error) {
	cfg, client, err := s.tvDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	current, err := s.resolveTVMatch(client, r.tmdbID)
	if err != nil {
		return nil, err
	}
	if current.Revision != target.Match.Revision {
		return nil, ErrTVMatchStale
	}
	series, err := readDestinationSeries(client, target.Match.TVDBID)
	if err != nil {
		return nil, err
	}
	var nativeID int
	if series != nil {
		nativeID = series.ID
	}
	return s.reviewDestination(id, r, cfg, nativeID, target.Match.Revision, func() ([]destinationRoot, error) { return readTVRoots(client) })
}

type tvDeliveryDestination struct {
	config   destinationConfig
	match    TVMatch
	before   *savedDestination
	saved    *savedDestination
	existing *sonarr.SeriesLocation
	boundID  int
}

func (s *Service) retryTVDestination(id int64, r *resolvedRequest) (*tvDeliveryDestination, error) {
	target, phase, boundID, err := s.loadTVTarget(id)
	if err != nil {
		return nil, err
	}
	cfg, client, err := s.tvDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	match, err := s.resolveTVMatch(client, r.tmdbID)
	if err != nil {
		return nil, err
	}
	if match.Revision != target.Match.Revision {
		return nil, ErrTVMatchStale
	}
	return s.prepareTVDeliveryDestination(id, r, cfg, client, target, phase, boundID)
}

func (s *Service) prepareTVDeliveryDestination(id int64, r *resolvedRequest, cfg destinationConfig, client *sonarr.Client, target *TVRequestTarget, phase string, boundID int) (*tvDeliveryDestination, error) {
	saved, err := loadDestination(s.db, id)
	if err != nil {
		return nil, err
	}
	if (saved == nil && cfg.Generation != 0) || (saved != nil && (saved.Generation != cfg.Generation || saved.InstanceID != cfg.InstanceID)) {
		return nil, errDestinationChanged
	}
	series, err := readDestinationSeries(client, target.Match.TVDBID)
	if err != nil {
		return nil, err
	}
	plan := &tvDeliveryDestination{config: cfg, match: target.Match, before: saved, saved: saved, existing: series, boundID: boundID}
	expected := boundID
	if saved != nil && saved.NativeID > 0 {
		if boundID > 0 && boundID != saved.NativeID {
			return nil, errDestinationChanged
		}
		expected = saved.NativeID
	}
	if target.RequestMode == RequestModeMissing && target.MediaCoverageRequired {
		var followerID int
		if err := s.db.QueryRow(`SELECT series_id FROM request_tv_follows WHERE request_id=?`, id).Scan(&followerID); err != nil {
			return nil, err
		}
		if followerID > 0 {
			if expected > 0 && expected != followerID {
				return nil, errDestinationChanged
			}
			expected = followerID
			plan.boundID = followerID
		}
	}
	if expected != 0 && (series == nil || series.ID != expected) {
		return nil, errDestinationChanged
	}
	if saved == nil && series != nil {
		if expected == 0 && (phase == "adding" || phase == "awaiting_metadata") {
			// Older in-flight adds have no root snapshot. The catalog cannot
			// establish which root was used before the restart.
			return nil, errTVAddUncertain
		}
		plan.saved = &savedDestination{InstanceID: cfg.InstanceID, Generation: cfg.Generation, NativeID: series.ID}
		return plan, nil
	}
	if expected != 0 {
		return plan, nil
	}
	if series != nil && phase != "adding" && phase != "awaiting_metadata" && phase != "complete" {
		return nil, errDestinationChanged
	}
	cfg, err = cfg.loadPolicy(s.db, r.userID)
	if err != nil {
		return nil, err
	}
	plan.config = cfg
	roots, err := readTVRoots(client)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		plan.saved, err = cfg.chooseDestination(r, destinationSelection{}, roots, "legacy", target.Match.Revision)
	} else {
		err = cfg.checkRoot(*saved, roots)
	}
	if err != nil {
		return nil, err
	}
	if series != nil {
		if !titleAtRoot(series.Path, series.RootFolderPath, plan.saved.Effective) {
			return nil, errDestinationChanged
		}
	} else {
		switch phase {
		case "adding", "complete":
			return nil, errTVAddUncertain
		case "awaiting_metadata":
			return nil, errTVAwaitingParent
		}
	}
	return plan, nil
}

func (p *tvDeliveryDestination) check(q requestquota.Queryer, id, userID int64) error {
	if err := checkTVMatchRevision(q, p.match); err != nil {
		return err
	}
	return checkDeliveryDestination(q, id, userID, p.config, p.before, p.saved, p.boundID != 0 || p.saved.NativeID != 0)
}

// Pin legacy work once and bind a positively verified native result before any
// follow-up monitoring. Neither operation marks a mutation as started.
func (s *Service) bindTVDeliveryDestination(ctx context.Context, id int64, token string, r *resolvedRequest, authority string, p *tvDeliveryDestination) error {
	tx, err := requestquota.Begin(s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkDestinationAuthority(tx, r, authority, tvDestinationService); err != nil {
		return err
	}
	if err := p.check(tx, id, r.userID); err != nil {
		return err
	}
	if err := checkDestinationDeliveryLease(tx, id, token); err != nil {
		return err
	}
	if p.before == nil {
		if err := storeDestination(tx, id, p.saved); err != nil {
			return err
		}
	}
	boundID := p.boundID
	if p.existing != nil {
		boundID = p.existing.ID
		if _, err := tx.Exec(`UPDATE request_tv_targets SET series_id=? WHERE request_id=?`, boundID, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	p.before, p.boundID = p.saved, boundID
	return nil
}

func tvDestinationFailure(err error) (string, string) {
	if errors.Is(err, sonarr.ErrSeriesLocationChanged) {
		err = errDestinationChanged
	}
	return destinationDeliveryState(err)
}

func (s *Service) repairTVDestination(r *resolvedRequest, recorded *TVRequestTarget, saved *savedDestination, next *TVRequestTarget, status, phase string, boundID int) (*savedDestination, error) {
	cfg := next.destinationConfig
	if (saved == nil && cfg.Generation != 0) || (saved != nil && (saved.Generation != cfg.Generation || saved.InstanceID != cfg.InstanceID)) {
		return nil, errDestinationChanged
	}
	sameParent := recorded != nil && recorded.Match.TVDBID == next.Match.TVDBID
	expected := boundID
	if saved != nil && saved.NativeID > 0 {
		expected = saved.NativeID
	}
	if next.nativeID > 0 {
		if sameParent {
			if expected > 0 && expected != next.nativeID {
				return nil, errDestinationChanged
			}
			if expected == 0 {
				if phase == "adding" || phase == "awaiting_metadata" {
					// Retry, rather than repair, reconciles a possible add.
					return nil, errDestinationChanged
				}
				if saved != nil && (phase != "complete" || !titleAtRoot(next.nativeLocation.Path, next.nativeLocation.RootFolderPath, saved.Effective)) {
					return nil, errDestinationChanged
				}
			}
		}
		return &savedDestination{InstanceID: cfg.InstanceID, Generation: cfg.Generation, NativeID: next.nativeID}, nil
	}
	if (saved != nil && saved.NativeID > 0) || (sameParent && (expected > 0 || status != StatusPending || phase != "queued")) {
		return nil, errDestinationChanged
	}
	cfg, err := cfg.loadPolicy(s.db, r.userID)
	if err != nil {
		return nil, err
	}
	roots, err := s.destinationRoots(cfg)
	if err != nil {
		return nil, err
	}
	next.destinationConfig = cfg
	if saved == nil {
		return cfg.chooseDestination(r, destinationSelection{}, roots, "legacy", next.Match.Revision)
	}
	if err := cfg.checkRoot(*saved, roots); err != nil {
		return nil, err
	}
	return saved, nil
}
