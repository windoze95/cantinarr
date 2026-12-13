package request

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
)

const movieDestinationService = "radarr"

func sameDestinationSubmission(saved, next *savedDestination, selection destinationSelection) bool {
	if saved == nil {
		return !selection.supplied()
	}
	if next == nil || saved.InstanceID != next.InstanceID || saved.Generation != next.Generation || saved.NativeID != next.NativeID {
		return false
	}
	return saved.Original == next.Original
}

func (s *Service) movieDestinationClient(cfg destinationConfig) (*radarr.Client, error) {
	if s.registry == nil {
		return nil, ErrArrInstanceInvalid
	}
	client, err := s.registry.FreshRadarrClient(cfg.InstanceID)
	if err != nil {
		return nil, ErrArrInstanceInvalid
	}
	if err := cfg.checkGeneration(s.db); err != nil {
		return nil, err
	}
	return client, nil
}

func readMovieRoots(client *radarr.Client) ([]destinationRoot, error) {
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

func readDestinationMovie(client *radarr.Client, tmdbID int) (*radarr.MovieLocation, error) {
	movie, err := client.GetVerifiedMovieByTMDB(tmdbID)
	if err != nil {
		return nil, errDestinationUnreadable
	}
	return movie, nil
}

func (s *Service) movieDestinationInstance(r *resolvedRequest) (destinationConfig, *radarr.Client, error) {
	cfg, err := s.destinationInstance(r, movieDestinationService)
	if err != nil {
		return cfg, nil, err
	}
	client, err := s.movieDestinationClient(cfg)
	return cfg, client, err
}

func (s *Service) destinationInstance(r *resolvedRequest, service string) (destinationConfig, error) {
	cfg := destinationConfig{InstanceID: r.instanceID, Service: service}
	if err := checkDestinationAssignment(s.db, r.userID, r.instanceID, service); err != nil {
		return cfg, err
	}
	err := s.db.QueryRow(`SELECT destination_generation FROM service_instances WHERE id=? AND service_type=?`,
		cfg.InstanceID, cfg.Service).Scan(&cfg.Generation)
	return cfg, err
}

func (c destinationConfig) intakeOptions(r *resolvedRequest, roots []destinationRoot, binding string) (DestinationOptions, destinationRoot, error) {
	view := DestinationOptions{Supported: true, Applicable: true, Choose: c.Policy.Choose, InstanceID: c.InstanceID, Choices: []DestinationOption{}}
	allowed := c.eligible(roots)
	if c.Policy.Choose {
		view.Choices = c.options(allowed, false)
	}
	automatic, err := c.automatic(roots)
	if err != nil {
		view.Blocker = err.Error()
	} else {
		view.DefaultKey = c.key(automatic)
	}
	view.Revision = destinationDigest("intake", r.userID, r.tmdbID, c, allowed, view.DefaultKey, binding)
	return view, automatic, err
}

func (c destinationConfig) chooseDestination(r *resolvedRequest, selection destinationSelection, roots []destinationRoot, source, binding string) (*savedDestination, error) {
	view, root, automaticErr := c.intakeOptions(r, roots, binding)
	if selection.DestinationKey != "" && !c.Policy.Choose {
		return nil, errDestinationChoice
	}
	if selection.supplied() && selection.DestinationRevision != view.Revision {
		return nil, errDestinationChanged
	}
	if selection.DestinationKey != "" {
		var err error
		root, err = destinationCandidate(c, c.eligible(roots), selection.DestinationKey)
		if err != nil {
			return nil, err
		}
		source = "requester"
	} else if automaticErr != nil {
		return nil, automaticErr
	}
	return &savedDestination{InstanceID: c.InstanceID, Generation: c.Generation, Original: root, Effective: root, Source: source, Scope: c.Policy.Scope}, nil
}

func (s *Service) movieRequestOptions(userID int64, instanceID string, tmdbID int) (*DestinationOptions, error) {
	authority, err := requestAuthority(s.db, userID)
	if err != nil {
		return nil, err
	}
	if err := s.checkContentPolicy(userID, s.userIsAdmin(userID), "movie", tmdbID); err != nil {
		return nil, err
	}
	instanceID, err = s.destinationLibrary(userID, instanceID, movieDestinationService)
	if err != nil {
		return nil, err
	}
	r := &resolvedRequest{userID: userID, instanceID: instanceID, tmdbID: tmdbID}
	cfg, client, err := s.movieDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	movie, err := readDestinationMovie(client, tmdbID)
	if err != nil {
		return nil, err
	}
	view := DestinationOptions{Supported: true, InstanceID: instanceID, Choices: []DestinationOption{}}
	if movie == nil {
		cfg, err = cfg.loadPolicy(s.db, userID)
		if err != nil {
			return nil, err
		}
		roots, err := readMovieRoots(client)
		if err != nil {
			return nil, err
		}
		// Keep the options usable for explicit choice even if the configured
		// automatic destination is stale. The blocker describes automatic use.
		view, _, _ = cfg.intakeOptions(r, roots, "")
	} else {
		view.ExistingTitleRevision = cfg.existingTitleRevision(r, movie.ID, "")
	}
	if err := s.checkDestinationRead(r, authority, cfg); err != nil {
		return nil, err
	}
	return &view, nil
}

func (s *Service) destinationLibrary(userID int64, instanceID, service string) (string, error) {
	if instanceID == "" && s.registry != nil {
		var err error
		instanceID, err = s.registry.AssignedDefaultInstanceID(userID, service)
		if err != nil {
			return "", err
		}
	}
	if instanceID != "" {
		return instanceID, checkDestinationAssignment(s.db, userID, instanceID, service)
	}
	var configured bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM service_instances WHERE service_type=?)`, service).Scan(&configured); err != nil {
		return "", err
	}
	if configured {
		return "", ErrArrInstanceForbidden
	}
	return "", nil
}

func (s *Service) checkDestinationRead(r *resolvedRequest, authority string, cfg destinationConfig) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkDestinationAssignment(tx, r.userID, cfg.InstanceID, cfg.Service); err != nil {
		return err
	}
	current, err := requestAuthority(tx, r.userID)
	if err != nil {
		return err
	}
	if current != authority {
		return errDestinationChanged
	}
	return cfg.check(tx, r.userID)
}

// The original is audit evidence. Keeping it validates it as the effective
// root; an explicit replacement validates the replacement independently.
type destinationReview struct {
	config    destinationConfig
	saved     *savedDestination
	candidate *savedDestination
	choices   []destinationRoot
	view      DestinationOptions
	blocked   error
}

func (s *Service) reviewMovieDestination(id int64, r *resolvedRequest) (*destinationReview, error) {
	cfg, client, err := s.movieDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	movie, err := readDestinationMovie(client, r.tmdbID)
	if err != nil {
		return nil, err
	}
	var nativeID int
	if movie != nil {
		nativeID = movie.ID
	}
	return s.reviewDestination(id, r, cfg, nativeID, "", func() ([]destinationRoot, error) { return readMovieRoots(client) })
}

func (s *Service) reviewDestination(id int64, r *resolvedRequest, cfg destinationConfig, nativeID int, binding string, loadRoots func() ([]destinationRoot, error)) (*destinationReview, error) {
	saved, err := loadDestination(s.db, id)
	if err != nil {
		return nil, err
	}
	if saved == nil && cfg.Generation != 0 {
		return nil, errDestinationChanged
	}
	if saved != nil && (saved.Generation != cfg.Generation || saved.InstanceID != cfg.InstanceID) {
		return nil, errDestinationChanged
	}
	out := &destinationReview{config: cfg, saved: saved, candidate: saved}
	out.view = DestinationOptions{Supported: true, InstanceID: cfg.InstanceID, Choices: []DestinationOption{}}
	if saved != nil && saved.NativeID != nativeID {
		return nil, errDestinationChanged
	}
	if nativeID != 0 {
		out.candidate = &savedDestination{InstanceID: cfg.InstanceID, Generation: cfg.Generation, NativeID: nativeID}
		return out, nil
	}
	cfg, err = cfg.loadPolicy(s.db, r.userID)
	if err != nil {
		return nil, err
	}
	out.config = cfg
	roots, err := loadRoots()
	if err != nil {
		return nil, err
	}
	if saved == nil {
		out.candidate, out.blocked = cfg.chooseDestination(r, destinationSelection{}, roots, "legacy", binding)
	} else {
		out.blocked = cfg.checkRoot(*saved, roots)
		out.view.Original, out.view.Effective = destinationSummaries(saved)
		original := *saved
		original.Effective, original.Override = saved.Original, false
		originalLive := cfg.checkRoot(original, roots) == nil
		effectiveLive := out.blocked == nil
		out.view.Original.Available, out.view.Effective.Available = &originalLive, &effectiveLive
	}
	if cfg.Policy.Scope != destinationDefaultOnly && !(saved != nil && saved.Scope != destinationDefaultOnly && cfg.Policy.Revision == 0) {
		out.choices = cfg.eligible(roots)
	}
	if out.blocked != nil {
		out.view.Blocker = out.blocked.Error()
	}
	out.view.Applicable = true
	out.view.Choices = cfg.options(out.choices, true)
	out.view.Choose = len(out.choices) > 0
	out.view.Revision = destinationDigest("review", id, cfg, saved, out.choices, out.view.Blocker, binding)
	return out, nil
}

func (r *destinationReview) decision(selection destinationSelection) (*savedDestination, error) {
	if selection.supplied() && selection.DestinationKey == "" {
		return nil, errInvalidDestination
	}
	if selection.supplied() && !r.view.Applicable {
		return nil, errDestinationExisting
	}
	if selection.DestinationKey == "" {
		return r.candidate, r.blocked
	}
	if selection.DestinationRevision != r.view.Revision {
		return nil, errDestinationChanged
	}
	root, err := destinationCandidate(r.config, r.choices, selection.DestinationKey)
	if err != nil {
		return nil, err
	}
	if r.candidate == nil {
		// This older row has no recorded original; an override cannot invent one.
		return nil, errDestinationMissing
	}
	next := *r.candidate
	next.Effective, next.Override, next.Scope = root, true, r.config.Policy.Scope
	return &next, nil
}

func (r *destinationReview) check(tx *sql.Tx, id, userID int64) error {
	if err := checkSavedDestination(tx, id, r.saved); err != nil {
		return err
	}
	if err := checkDestinationAssignment(tx, userID, r.config.InstanceID, r.config.Service); err != nil {
		return err
	}
	return r.config.check(tx, userID)
}

func destinationDeliveryState(err error) (state, code string) {
	var failure *destinationError
	switch {
	case errors.As(err, &failure):
		if failure.status == 503 {
			return "retry", failure.code
		}
		return "attention", failure.code
	case errors.Is(err, ErrArrInstanceForbidden), errors.Is(err, ErrArrInstanceInvalid), errors.Is(err, ErrTitleNotAvailable):
		return "attention", "access_unavailable"
	default:
		return "retry", "library_unavailable"
	}
}

// A native record after an ambiguous POST is only evidence of delivery when
// it identifies the exact movie and location. Never adopt a different root.
func movieAtRoot(movie *radarr.MovieLocation, root destinationRoot) bool {
	return titleAtRoot(movie.Path, movie.RootFolderPath, root)
}

func titleAtRoot(path, reportedRoot string, root destinationRoot) bool {
	if reportedRoot != "" && reportedRoot != root.Path {
		return false
	}
	if path == "" {
		return reportedRoot == root.Path
	}
	delimiters := "/"
	if strings.Contains(root.Path, `\`) && !strings.HasPrefix(root.Path, "/") {
		delimiters = `/\`
	}
	path = strings.TrimRight(path, delimiters)
	separator := strings.LastIndexAny(path, delimiters)
	return separator >= 0 && strings.TrimRight(path[:separator+1], delimiters) == strings.TrimRight(root.Path, delimiters)
}

func checkMovieDestinationAuthority(q requestquota.Queryer, r *resolvedRequest, expected string) error {
	return checkDestinationAuthority(q, r, expected, movieDestinationService)
}

func checkDestinationAuthority(q requestquota.Queryer, r *resolvedRequest, expected, service string) error {
	if err := checkDestinationAssignment(q, r.userID, r.instanceID, service); err != nil {
		return err
	}
	current, err := requestAuthority(q, r.userID)
	if err != nil {
		return err
	}
	if current != expected {
		return errDestinationChanged
	}
	return nil
}

type movieDeliveryDestination struct {
	config    destinationConfig
	before    *savedDestination
	saved     *savedDestination
	client    *radarr.Client
	existing  *radarr.MovieLocation
	recovered bool
}

func (s *Service) prepareMovieDeliveryDestination(id int64, r *resolvedRequest) (*movieDeliveryDestination, error) {
	cfg, client, err := s.movieDestinationInstance(r)
	if err != nil {
		return nil, err
	}
	saved, err := loadDestination(s.db, id)
	if err != nil {
		return nil, err
	}
	if saved == nil && cfg.Generation != 0 {
		return nil, errDestinationChanged
	}
	if saved != nil && (saved.Generation != cfg.Generation || saved.InstanceID != cfg.InstanceID) {
		return nil, errDestinationChanged
	}
	movie, err := readDestinationMovie(client, r.tmdbID)
	if err != nil {
		return nil, err
	}
	plan := &movieDeliveryDestination{config: cfg, before: saved, saved: saved, client: client, existing: movie}
	if saved == nil && movie != nil {
		plan.saved = &savedDestination{InstanceID: cfg.InstanceID, Generation: cfg.Generation, NativeID: movie.ID}
		return plan, nil
	}
	if saved != nil && saved.NativeID != 0 {
		if movie == nil || movie.ID != saved.NativeID {
			return nil, errDestinationChanged
		}
		return plan, nil
	}
	var started int64
	if err := s.db.QueryRow(`SELECT delivery_started_at FROM request_dispatch WHERE request_id=? AND format=''`, id).Scan(&started); err != nil {
		return nil, err
	}
	if movie != nil && started == 0 {
		return nil, errDestinationChanged
	}
	cfg, err = cfg.loadPolicy(s.db, r.userID)
	if err != nil {
		return nil, err
	}
	plan.config = cfg
	roots, err := readMovieRoots(client)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		plan.saved, err = cfg.chooseDestination(r, destinationSelection{}, roots, "legacy", "")
		return plan, err
	}
	if err := cfg.checkRoot(*saved, roots); err != nil {
		return nil, err
	}
	if movie != nil {
		if !movieAtRoot(movie, saved.Effective) {
			return nil, errDestinationChanged
		}
		plan.recovered = true
	}
	return plan, nil
}

func (p *movieDeliveryDestination) check(q requestquota.Queryer, id, userID int64) error {
	return checkDeliveryDestination(q, id, userID, p.config, p.before, p.saved, p.saved.NativeID > 0)
}

func checkDeliveryDestination(q requestquota.Queryer, id, userID int64, cfg destinationConfig, before, saved *savedDestination, existing bool) error {
	if err := checkSavedDestination(q, id, before); err != nil {
		return err
	}
	if existing {
		return cfg.checkGeneration(q)
	}
	current, err := cfg.loadPolicy(q, userID)
	if err != nil {
		return err
	}
	if destinationDigest(current.Policy) != destinationDigest(cfg.Policy) {
		return errDestinationChanged
	}
	// When policy has been explicitly reduced to Default only, the saved
	// destination may still need to match that policy's current default.
	if before == nil || (cfg.Policy.Scope == destinationDefaultOnly && (saved.Scope != destinationDefaultOnly || saved.Override)) {
		return cfg.check(q, userID)
	}
	return nil
}

func (s *Service) pinMovieDeliveryDestination(ctx context.Context, id int64, token string, r *resolvedRequest, authority string, plan *movieDeliveryDestination) error {
	var tx *sql.Tx
	var err error
	if plan.before == nil {
		tx, err = requestquota.Begin(s.db)
	} else {
		tx, err = s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	}
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkMovieDestinationAuthority(tx, r, authority); err != nil {
		return err
	}
	if err := plan.check(tx, id, r.userID); err != nil {
		return err
	}
	if plan.before != nil {
		return nil
	}
	if err := checkDestinationDeliveryLease(tx, id, token); err != nil {
		return err
	}
	if err := storeDestination(tx, id, plan.saved); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	plan.before = plan.saved
	return nil
}

func (p *movieDeliveryDestination) checkAdd(r *resolvedRequest, path string, prepare func() error) error {
	if path == "" || path != p.saved.Effective.Path || p.saved.NativeID != 0 {
		return errDestinationChanged
	}
	if err := prepare(); err != nil {
		return err
	}
	movie, err := readDestinationMovie(p.client, r.tmdbID)
	if err != nil {
		return err
	}
	if movie != nil {
		return errDestinationChanged
	}
	roots, err := readMovieRoots(p.client)
	if err != nil {
		return err
	}
	return p.config.checkRoot(*p.saved, roots)
}
