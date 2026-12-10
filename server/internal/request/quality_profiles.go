package request

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

const (
	movieProfileAttention = "movie_profile_unavailable"
	tvProfileAttention    = "tv_profile_unavailable"
	missingTVAttention    = "missing_tv_profile_restricted"
)

var (
	errProfileNotAllowed    = errors.New("the selected quality profile is not allowed or no longer exists in this library")
	errProfilesUnreadable   = errors.New("could not read quality profiles for this library")
	errProfilePolicyChanged = errors.New("request quality settings changed; refresh and try again")
	errMissingTVRestricted  = errors.New("Missing TV is unavailable with quality profile restrictions in this library. You can request a library copy instead.")
)

type qualityProfilePolicy []int

// Table names are internal constants; they are never taken from a route or
// request body. Keeping the stores separate preserves the existing Radarr rows.
type profilePolicyTable string

const (
	radarrProfilePolicies profilePolicyTable = "user_radarr_request_profiles"
	sonarrProfilePolicies profilePolicyTable = "user_sonarr_request_profiles"
)

func (table profilePolicyTable) read(q requestquota.Queryer, userID int64, instanceID string) (qualityProfilePolicy, error) {
	var raw string
	err := q.QueryRow(`SELECT profile_ids FROM `+string(table)+` WHERE user_id=? AND instance_id=?`, userID, instanceID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var policy qualityProfilePolicy
	if err = json.Unmarshal([]byte(raw), &policy); err != nil {
		return nil, err
	}
	return policy, nil
}

func (p qualityProfilePolicy) allows(id int) bool {
	return len(p) == 0 || slices.Contains(p, id)
}

func (p qualityProfilePolicy) filter(profiles []QualityProfile) []QualityProfile {
	out := []QualityProfile{}
	for _, profile := range profiles {
		if p.allows(profile.ID) {
			out = append(out, profile)
		}
	}
	return out
}

func (p qualityProfilePolicy) checkSnapshot(q requestquota.Queryer, r *resolvedRequest) error {
	table := radarrProfilePolicies
	if r.mediaType == "tv" {
		table = sonarrProfilePolicies
	}
	current, err := table.read(q, r.userID, r.instanceID)
	if err != nil {
		return err
	}
	if !slices.Equal(current, p) {
		return errProfilePolicyChanged
	}
	return nil
}

// Choose an allowed default at intake. Once a concrete restricted profile is
// saved, replay validates that exact ID instead of calling this chooser again.
func (p qualityProfilePolicy) choose(profiles []QualityProfile, preferred, explicit int) (int, error) {
	if explicit != 0 {
		return explicit, p.validate(profiles, explicit)
	}
	if p.validate(profiles, preferred) == nil {
		return preferred, nil
	}
	for _, profile := range profiles {
		if p.allows(profile.ID) {
			return profile.ID, nil
		}
	}
	return 0, errProfileNotAllowed
}

func (p qualityProfilePolicy) validate(profiles []QualityProfile, id int) error {
	if id <= 0 || !p.allows(id) || !slices.ContainsFunc(profiles, func(profile QualityProfile) bool { return profile.ID == id }) {
		return errProfileNotAllowed
	}
	return nil
}

// A decision or retry uses the original requester's policy even when the
// operator is an administrator. Keep unrestricted legacy replay unchanged.
func checkSavedProfile(load func() ([]QualityProfile, error), savedID int, pinned bool, policy qualityProfilePolicy, override int) (profileID int, blocked bool, err error) {
	if len(policy) == 0 && !pinned {
		return override, false, nil
	}
	if savedID <= 0 || !policy.allows(savedID) {
		return 0, true, nil
	}
	profiles, err := load()
	if err != nil {
		return 0, false, err
	}
	if policy.validate(profiles, savedID) != nil {
		return 0, true, nil
	}
	if override != 0 {
		return override, false, policy.validate(profiles, override)
	}
	return savedID, false, nil
}

func checkSavedMovieProfile(client *radarr.Client, r *resolvedRequest, policy qualityProfilePolicy, override int) (int, bool, error) {
	return checkSavedProfile(func() ([]QualityProfile, error) { return readLiveMovieProfiles(client) }, r.qualityProfileID, r.movieProfilePinned, policy, override)
}

func readLiveMovieProfiles(client *radarr.Client) ([]QualityProfile, error) {
	profiles, err := client.GetQualityProfiles()
	if err != nil {
		return nil, errProfilesUnreadable
	}
	out := make([]QualityProfile, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, QualityProfile(profile))
	}
	return out, nil
}

func readLiveTVProfiles(client *sonarr.Client) ([]QualityProfile, error) {
	profiles, err := client.GetQualityProfiles()
	if err != nil {
		return nil, errProfilesUnreadable
	}
	out := make([]QualityProfile, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, QualityProfile(profile))
	}
	return out, nil
}

type qualityProfileSettings struct {
	Profiles          []QualityProfile `json:"profiles"`
	AllowedProfileIDs []int            `json:"allowed_profile_ids"`
}

// The editor is scoped to an explicitly assigned library. Restricting
// profiles is independent of managing access to that library.
func (s *Service) profileEditor(actorID, userID int64, instanceID, serviceType string) (func() ([]QualityProfile, error), string, error) {
	if !s.userIsAdmin(actorID) {
		return nil, "", ErrTVMatchAdmin
	}
	if instanceID == "" {
		return nil, "", ErrArrInstanceInvalid
	}
	authority, err := requestAuthority(s.db, userID)
	if err != nil {
		return nil, "", err
	}
	if s.registry == nil {
		return nil, "", ErrArrInstanceInvalid
	}
	assigned, err := s.registry.UserCanAccessInstance(userID, instanceID, serviceType)
	if err != nil {
		return nil, "", err
	}
	if !assigned {
		return nil, "", ErrArrInstanceForbidden
	}
	if serviceType == "sonarr" {
		client, _, err := s.resolveSonarr(userID, instanceID)
		return func() ([]QualityProfile, error) { return readLiveTVProfiles(client) }, authority, err
	}
	client, _, err := s.resolveRadarr(userID, instanceID)
	return func() ([]QualityProfile, error) { return readLiveMovieProfiles(client) }, authority, err
}

func (s *Service) getMovieProfileSettings(actorID, userID int64, instanceID string) (*qualityProfileSettings, error) {
	return s.getProfileSettings(actorID, userID, instanceID, "radarr", radarrProfilePolicies)
}

func (s *Service) getProfileSettings(actorID, userID int64, instanceID, serviceType string, table profilePolicyTable) (*qualityProfileSettings, error) {
	load, authority, err := s.profileEditor(actorID, userID, instanceID, serviceType)
	if err != nil {
		return nil, err
	}
	profiles, err := load()
	if err != nil {
		return nil, err
	}
	tx, err := s.beginRequest(userID, authority)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	policy, err := table.read(tx, userID, instanceID)
	if err != nil {
		return nil, err
	}
	return &qualityProfileSettings{Profiles: profiles, AllowedProfileIDs: append([]int{}, policy...)}, nil
}

func (s *Service) setMovieProfileSettings(actorID, userID int64, instanceID string, ids []int) error {
	return s.setProfileSettings(actorID, userID, instanceID, "radarr", radarrProfilePolicies, ids)
}

func (s *Service) setProfileSettings(actorID, userID int64, instanceID, serviceType string, table profilePolicyTable, ids []int) error {
	load, authority, err := s.profileEditor(actorID, userID, instanceID, serviceType)
	if err != nil {
		return err
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 0 {
		profiles, err := load()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err = (qualityProfilePolicy(nil)).validate(profiles, id); err != nil {
				return err
			}
		}
	}
	tx, err := s.beginRequest(userID, authority)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	role, err := requestquota.Role(tx, actorID)
	if err != nil {
		return err
	}
	if role != "admin" {
		return ErrTVMatchAdmin
	}
	if len(ids) == 0 {
		_, err = tx.Exec(`DELETE FROM `+string(table)+` WHERE user_id=? AND instance_id=?`, userID, instanceID)
	} else {
		raw, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO `+string(table)+`(user_id,instance_id,profile_ids) VALUES (?,?,?)
			ON CONFLICT(user_id,instance_id) DO UPDATE SET profile_ids=excluded.profile_ids`, userID, instanceID, string(raw)); err != nil {
			return err
		}
		// Show blocked approvals immediately, keeping the original profile and
		// the approval gate. An in-flight delivery owns its own final check.
		if serviceType == "sonarr" {
			err = blockPendingTVProfiles(tx, userID, instanceID, string(raw))
		} else {
			_, err = tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='',next_attempt_at=0
				WHERE format='' AND state IN ('approval','queued','retry') AND request_id IN (
					SELECT id FROM request_log WHERE user_id=? AND instance_id=? AND media_type='movie'
					AND status='pending' AND quality_profile_id NOT IN (SELECT value FROM json_each(?)))`,
				movieProfileAttention, userID, instanceID, string(raw))
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
