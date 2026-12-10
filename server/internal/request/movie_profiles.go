package request

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
)

const movieProfileAttention = "movie_profile_unavailable"

var (
	errMovieProfileNotAllowed    = errors.New("the selected quality profile is not allowed or no longer exists in this movie library")
	errMovieProfilesUnreadable   = errors.New("could not read quality profiles for this movie library")
	errMovieProfilePolicyChanged = errors.New("movie request quality settings changed; refresh and try again")
)

type movieProfilePolicy []int

func readMovieProfilePolicy(q requestquota.Queryer, userID int64, instanceID string) (movieProfilePolicy, error) {
	var raw string
	err := q.QueryRow(`SELECT profile_ids FROM user_radarr_request_profiles WHERE user_id=? AND instance_id=?`, userID, instanceID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var policy movieProfilePolicy
	if err = json.Unmarshal([]byte(raw), &policy); err != nil {
		return nil, err
	}
	return policy, nil
}

func (p movieProfilePolicy) allows(id int) bool {
	return len(p) == 0 || slices.Contains(p, id)
}

func (p movieProfilePolicy) filter(profiles []radarr.QualityProfile) []QualityProfile {
	out := []QualityProfile{}
	for _, profile := range profiles {
		if p.allows(profile.ID) {
			out = append(out, QualityProfile{ID: profile.ID, Name: profile.Name})
		}
	}
	return out
}

func (p movieProfilePolicy) checkSnapshot(q requestquota.Queryer, r *resolvedRequest) error {
	current, err := readMovieProfilePolicy(q, r.userID, r.instanceID)
	if err != nil {
		return err
	}
	if !slices.Equal(current, p) {
		return errMovieProfilePolicyChanged
	}
	return nil
}

// Choose an allowed default at intake. Once a concrete restricted profile is
// saved, replay validates that exact ID instead of calling this chooser again.
func (p movieProfilePolicy) choose(profiles []radarr.QualityProfile, preferred, explicit int) (int, error) {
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
	return 0, errMovieProfileNotAllowed
}

func (p movieProfilePolicy) validate(profiles []radarr.QualityProfile, id int) error {
	if id <= 0 || !p.allows(id) || !radarrProfileExists(profiles, id) {
		return errMovieProfileNotAllowed
	}
	return nil
}

// A decision or retry uses the original requester's policy even when the
// operator is an administrator. Keep unrestricted legacy replay unchanged.
func checkSavedMovieProfile(client *radarr.Client, r *resolvedRequest, policy movieProfilePolicy, override int) (profileID int, blocked bool, err error) {
	if len(policy) == 0 && !r.movieProfilePinned {
		return override, false, nil
	}
	if r.qualityProfileID <= 0 || !policy.allows(r.qualityProfileID) {
		return 0, true, nil
	}
	profiles, err := readLiveMovieProfiles(client)
	if err != nil {
		return 0, false, err
	}
	if policy.validate(profiles, r.qualityProfileID) != nil {
		return 0, true, nil
	}
	if override != 0 {
		return override, false, policy.validate(profiles, override)
	}
	return r.qualityProfileID, false, nil
}

func readLiveMovieProfiles(client *radarr.Client) ([]radarr.QualityProfile, error) {
	profiles, err := client.GetQualityProfiles()
	if err != nil {
		return nil, errMovieProfilesUnreadable
	}
	return profiles, nil
}

type movieProfileSettings struct {
	Profiles          []QualityProfile `json:"profiles"`
	AllowedProfileIDs []int            `json:"allowed_profile_ids"`
}

// The editor is scoped to an explicitly assigned Radarr library. Restricting
// profiles is independent of managing access to that library.
func (s *Service) movieProfileEditor(actorID, userID int64, instanceID string) (*radarr.Client, string, error) {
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
	assigned, err := s.registry.UserCanAccessInstance(userID, instanceID, "radarr")
	if err != nil {
		return nil, "", err
	}
	if !assigned {
		return nil, "", ErrArrInstanceForbidden
	}
	client, _, err := s.resolveRadarr(userID, instanceID)
	return client, authority, err
}

func (s *Service) getMovieProfileSettings(actorID, userID int64, instanceID string) (*movieProfileSettings, error) {
	client, authority, err := s.movieProfileEditor(actorID, userID, instanceID)
	if err != nil {
		return nil, err
	}
	profiles, err := readLiveMovieProfiles(client)
	if err != nil {
		return nil, err
	}
	tx, err := s.beginRequest(userID, authority)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	policy, err := readMovieProfilePolicy(tx, userID, instanceID)
	if err != nil {
		return nil, err
	}
	return &movieProfileSettings{Profiles: (movieProfilePolicy(nil)).filter(profiles), AllowedProfileIDs: append([]int{}, policy...)}, nil
}

func (s *Service) setMovieProfileSettings(actorID, userID int64, instanceID string, ids []int) error {
	client, authority, err := s.movieProfileEditor(actorID, userID, instanceID)
	if err != nil {
		return err
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 0 {
		profiles, err := readLiveMovieProfiles(client)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err = (movieProfilePolicy(nil)).validate(profiles, id); err != nil {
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
		_, err = tx.Exec(`DELETE FROM user_radarr_request_profiles WHERE user_id=? AND instance_id=?`, userID, instanceID)
	} else {
		raw, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO user_radarr_request_profiles(user_id,instance_id,profile_ids) VALUES (?,?,?)
			ON CONFLICT(user_id,instance_id) DO UPDATE SET profile_ids=excluded.profile_ids`, userID, instanceID, string(raw)); err != nil {
			return err
		}
		// Show blocked approvals immediately, keeping the original profile and
		// the approval gate. An in-flight delivery owns its own final check.
		_, err = tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='',next_attempt_at=0
			WHERE format='' AND state IN ('approval','queued','retry') AND request_id IN (
				SELECT id FROM request_log WHERE user_id=? AND instance_id=? AND media_type='movie'
				AND status='pending' AND quality_profile_id NOT IN (SELECT value FROM json_each(?)))`,
			movieProfileAttention, userID, instanceID, string(raw))
		if err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
