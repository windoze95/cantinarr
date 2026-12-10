package request

import (
	"database/sql"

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
	// Explicit Missing TV and accepted followers cannot use the regular-series
	// policy. Older targets with no coverage requirement use regular delivery.
	const missing = `(COALESCE(json_extract(t.snapshot,'$.explicit_missing'),0)
		OR COALESCE(json_extract(t.snapshot,'$.requires_media_coverage'),0))`
	if _, err := tx.Exec(`UPDATE request_log SET tv_profile_pinned=1 WHERE user_id=? AND instance_id=? AND media_type='tv' AND status='pending'
		AND quality_profile_id>0 AND NOT EXISTS(SELECT 1 FROM request_tv_targets t WHERE t.request_id=request_log.id AND `+missing+`)`,
		userID, instanceID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE request_dispatch SET state='attention',
		code=CASE WHEN request_id IN (SELECT t.request_id FROM request_tv_targets t WHERE `+missing+`) THEN ? ELSE ? END,
		message='',next_attempt_at=0
		WHERE format='' AND state IN ('approval','queued','retry') AND request_id IN (
			SELECT r.id FROM request_log r LEFT JOIN request_tv_targets t ON t.request_id=r.id
			WHERE r.user_id=? AND r.instance_id=? AND r.media_type='tv' AND r.status='pending'
			  AND (`+missing+` OR COALESCE(r.quality_profile_id,0) NOT IN (SELECT value FROM json_each(?))))`,
		missingTVAttention, tvProfileAttention, userID, instanceID, ids)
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
	if r.isMissingTV() {
		if len(policy) != 0 {
			return missingTVAttention, nil
		}
		return "", nil
	}
	if len(policy) == 0 && !r.tvProfilePinned {
		return "", nil
	}
	client, _, err := s.resolveSonarr(r.userID, r.instanceID)
	if err != nil {
		return "", err
	}
	_, blocked, err := checkSavedProfile(func() ([]QualityProfile, error) {
		return readLiveTVProfiles(client)
	}, r.qualityProfileID, r.tvProfilePinned, policy, override)
	if blocked {
		return tvProfileAttention, nil
	}
	return "", err
}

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
	if r.isMissingTV() {
		if len(policy) != 0 {
			return errMissingTVRestricted
		}
		return nil
	}
	if len(policy) == 0 && !r.tvProfilePinned {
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
