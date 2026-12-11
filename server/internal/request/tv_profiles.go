package request

import (
	"database/sql"
	"errors"

	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

func (s *Service) fillTVRequestOptions(opts *RequestOptions, userID int64, instanceID string) error {
	client, id, err := s.resolveSonarr(userID, instanceID)
	if err != nil || client == nil {
		return err
	}
	var profiles []QualityProfile
	var readErr error
	if opts.CanChooseQuality {
		profiles, readErr = readLiveTVProfiles(client)
		if _, _, err = s.resolveSonarr(userID, id); err != nil {
			return err
		}
	}
	policy, err := sonarrProfilePolicies.read(s.db, userID, id)
	if err != nil {
		return err
	}
	opts.TVProfileRestricted = len(policy) != 0
	if readErr != nil && opts.TVProfileRestricted {
		return readErr
	}
	opts.QualityProfiles = policy.filter(profiles)
	return nil
}

func (r *resolvedRequest) isMissingTV() bool {
	return r.explicitMissingTV || r.mediaCoverageRequired
}

func blockPendingTVProfiles(tx *sql.Tx, userID int64, instanceID, ids string) error {
	if _, err := tx.Exec(`UPDATE request_log SET tv_profile_pinned=1 WHERE user_id=? AND instance_id=? AND media_type='tv' AND status='pending'
		AND quality_profile_id>0`,
		userID, instanceID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE request_dispatch SET state='attention',code=?,message='',next_attempt_at=0
		WHERE format='' AND state IN ('approval','queued','retry') AND request_id IN (
			SELECT r.id FROM request_log r
			WHERE r.user_id=? AND r.instance_id=? AND r.media_type='tv' AND r.status='pending'
			  AND COALESCE(r.quality_profile_id,0) NOT IN (SELECT value FROM json_each(?)))`,
		tvProfileAttention, userID, instanceID, ids)
	return err
}

func (s *Service) readTVProfileDecision(r *resolvedRequest, override int) (qualityProfilePolicy, string, error) {
	policy, err := sonarrProfilePolicies.read(s.db, r.userID, r.instanceID)
	if err != nil {
		return nil, "", err
	}
	blocked, err := s.reviewTVProfile(r, policy, override)
	return policy, blocked, err
}

func (s *Service) reviewTVProfile(r *resolvedRequest, policy qualityProfilePolicy, override int) (string, error) {
	if !r.checksTVProfile(policy) {
		return "", nil
	}
	client, _, err := s.resolveSonarr(r.userID, r.instanceID)
	if err != nil {
		return "", err
	}
	checkOverride := override
	if r.isMissingTV() {
		checkOverride = 0
	}
	_, blocked, err := checkSavedProfile(func() ([]QualityProfile, error) {
		return readLiveTVProfiles(client)
	}, r.qualityProfileID, r.tvProfilePinned, policy, checkOverride)
	if blocked {
		return tvProfileAttention, nil
	}
	if err == nil && r.isMissingTV() && override != 0 && override != r.qualityProfileID {
		return "", errProfileNotAllowed
	}
	return "", err
}

func (r *resolvedRequest) checksTVProfile(policy qualityProfilePolicy) bool {
	return len(policy) != 0 || r.tvProfilePinned
}

// Legacy unrestricted defaults still follow Sonarr's ordering. A checked
// request always uses its saved profile; the mutation guard validates it live.
func tvAddProfile(client *sonarr.Client, r *resolvedRequest, policy qualityProfilePolicy) (int, error) {
	if r.checksTVProfile(policy) {
		return r.qualityProfileID, nil
	}
	profiles, err := client.GetQualityProfiles()
	if err != nil {
		return 0, err
	}
	if len(profiles) == 0 {
		return 0, errNoTVProfiles
	}
	if sonarrProfileExists(profiles, r.qualityProfileID) {
		return r.qualityProfileID, nil
	}
	return profiles[0].ID, nil
}

var errNoTVProfiles = errors.New("Sonarr has no request profile")

// Policy edits can pin older pending requests. Recheck the saved choice under
// the write lock even if a policy was added and then cleared during review.
func checkTVProfileSnapshot(q requestquota.Queryer, id int64, r *resolvedRequest) error {
	var savedID int
	var pinned bool
	err := q.QueryRow(`SELECT COALESCE(quality_profile_id,0),tv_profile_pinned FROM request_log WHERE id=?`, id).Scan(&savedID, &pinned)
	if err != nil {
		return err
	}
	if savedID != r.qualityProfileID || pinned != r.tvProfilePinned {
		return errProfilePolicyChanged
	}
	return nil
}

// Check the exact add profile or the effective profile of the existing series
// at the mutation boundary. Monitoring never changes an existing profile.
func checkTVMutationProfile(client *sonarr.Client, r *resolvedRequest, policy qualityProfilePolicy, addProfile, seriesID int) error {
	if !r.checksTVProfile(policy) {
		return nil
	}
	profiles, err := readLiveTVProfiles(client)
	if err != nil {
		return err
	}
	if err = policy.validate(profiles, r.qualityProfileID); err != nil {
		return err
	}
	if seriesID != 0 {
		series, err := client.GetSeries(seriesID)
		if err != nil {
			return err
		}
		if series.ID != seriesID || series.TvdbID != r.tvdbID {
			return ErrTVMatchStale
		}
		return policy.validate(profiles, series.QualityProfileID)
	}
	if addProfile != r.qualityProfileID {
		return errProfileNotAllowed
	}
	return nil
}
