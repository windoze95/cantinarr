package auth

import (
	"database/sql"
	"errors"
	"fmt"
)

var errDeleteUserForbidden = errors.New("admin access required")

type userDeletionConflict string

func (e userDeletionConflict) Error() string { return string(e) }

// Check work and detach history under the same SQLite writer lock as the
// account delete. The archive must never participate in live ownership.
func prepareUserDeletion(tx *sql.Tx, userID int64) error {
	checks := []struct {
		query   string
		message userDeletionConflict
	}{
		{`SELECT r.id FROM request_log r
		  WHERE (r.user_id=?1 OR EXISTS (SELECT 1 FROM book_request_waiters w WHERE w.request_id=r.id AND w.user_id=?1))
		    AND (r.status='pending' OR EXISTS (SELECT 1 FROM request_dispatch d
		         WHERE d.request_id=r.id AND d.state NOT IN ('complete','cancelled')))
		  ORDER BY r.id LIMIT 1`,
			"Request %d is still open for this user. Finish or close it in Approvals, then try again. For a shared book, check the other readers before closing it."},
		{`SELECT r.id FROM request_log r WHERE r.approved_by=?1 AND r.media_type='movie'
		    AND EXISTS (SELECT 1 FROM request_dispatch d WHERE d.request_id=r.id AND d.state NOT IN ('complete','cancelled'))
		  ORDER BY r.id LIMIT 1`,
			"Movie request %d still uses this administrator's approval for delivery. Finish or close it in Approvals, then try again."},
		// Denial and cancellation both store 'denied' and stop scheduling
		// without rewriting the follow. Outstanding dispatches are checked above.
		{`SELECT f.request_id FROM request_tv_follows f JOIN request_log r ON r.id=f.request_id
		  WHERE r.user_id=?1 AND r.status<>'denied' AND f.state<>'stopped' ORDER BY f.request_id LIMIT 1`,
			"Request %d still follows TV episodes. Stop following it, then try again."},
		{`SELECT j.request_id FROM request_tag_jobs j JOIN request_log r ON r.id=j.request_id
		  LEFT JOIN service_instances i ON i.id=r.instance_id
		  WHERE (j.user_id=?1 AND j.state='processing')
		     OR (r.approved_by=?1 AND r.media_type='movie' AND j.user_id<>?1
		         AND (j.state='processing' OR (
		           j.state NOT IN ('applied','cancelled') AND r.status<>'denied' AND i.tag_requests=1
		           AND j.user_id=r.user_id AND j.format=''
		           AND EXISTS (SELECT 1 FROM request_dispatch d WHERE d.request_id=r.id AND d.format='' AND d.state='complete'))))
		  ORDER BY j.request_id LIMIT 1`,
			"Requester tagging for request %d still depends on this user. Wait for it to finish or review tagging in Request History, then try again."},
		{`SELECT id FROM issues WHERE reporter_id=?1 AND closed_at IS NULL
		  AND (status='awaiting_user' OR active_run_id IS NOT NULL) ORDER BY id LIMIT 1`,
			"Issue %d still has an active investigation or needs a reply. Review or resolve it in Issues, then try again."},
		{`SELECT a.id FROM agent_actions a LEFT JOIN agent_approval_rules r ON r.id=a.auto_rule_id
		  WHERE a.status='executing' AND (a.decided_by=?1 OR (r.status='active' AND (r.created_by=?1 OR r.rearmed_by=?1)))
		  ORDER BY a.id LIMIT 1`,
			"Issue action %d is still executing. Wait for it to settle in Issues, then try again."},
		{`SELECT id FROM profile_change_proposals
		  WHERE status='executing' AND (proposed_by=?1 OR decided_by=?1)
		    AND executing_at > datetime('now','-15 minutes') ORDER BY id LIMIT 1`,
			"AI proposal %d is still executing. Wait for it to settle in Profile approvals, then try again."},
	}
	for _, check := range checks {
		var id int64
		switch err := tx.QueryRow(check.query, userID).Scan(&id); err {
		case nil:
			return userDeletionConflict(fmt.Sprintf(string(check.message), id))
		case sql.ErrNoRows:
		default:
			return fmt.Errorf("check deletion dependencies: %w", err)
		}
	}

	updates := []string{
		`INSERT INTO deleted_users(id,username) SELECT id,username FROM users WHERE id=?1`,
		`INSERT INTO deleted_book_request_waiters(request_id,user_id,book_format)
		 SELECT w.request_id,w.user_id,w.book_format FROM book_request_waiters w JOIN request_log r ON r.id=w.request_id
		 WHERE w.user_id=?1
		   AND EXISTS (SELECT 1 FROM request_dispatch d WHERE d.request_id=r.id)`,
		`UPDATE request_log SET deleted_user_id=user_id,user_id=NULL WHERE user_id=?1`,
		`UPDATE request_log SET deleted_approved_by=approved_by,approved_by=NULL WHERE approved_by=?1`,
		`UPDATE issues SET deleted_reporter_id=reporter_id,reporter_id=NULL WHERE reporter_id=?1`,
		`UPDATE issue_messages SET deleted_author_id=author_id,author_id=NULL WHERE author_id=?1`,
		`UPDATE agent_actions SET deleted_decided_by=decided_by,decided_by=NULL WHERE decided_by=?1`,
		`UPDATE agent_approval_rules SET status='paused',paused_reason='An administrator responsible for this rule was deleted.',
		   paused_at=CURRENT_TIMESTAMP,paused_by_issue_id=NULL,updated_at=CURRENT_TIMESTAMP
		 WHERE status='active' AND (created_by=?1 OR rearmed_by=?1)`,
		`UPDATE agent_approval_rules SET deleted_created_by=created_by,created_by=NULL WHERE created_by=?1`,
		`UPDATE profile_change_proposals SET status='superseded',decided_at=CURRENT_TIMESTAMP,
		   result_text='The proposing account was removed. Nothing was written.'
		 WHERE proposed_by=?1 AND status='pending'`,
		`UPDATE request_tag_jobs SET state='cancelled',message='The requester account was removed.',
		   next_attempt_at=0,lease_token='',lease_until=0,updated_at=CURRENT_TIMESTAMP
		 WHERE user_id=?1 AND state NOT IN ('applied','cancelled')`,
		// Legacy mobile push registrations do not have a push binding whose
		// deletion would otherwise queue relay retirement.
		`INSERT OR IGNORE INTO push_relay_cleanup(target)
		 SELECT p.device_id FROM push_tokens p JOIN devices d ON d.id=p.device_id WHERE d.user_id=?1`,
	}
	for _, statement := range updates {
		if _, err := tx.Exec(statement, userID); err != nil {
			return fmt.Errorf("detach user history and access: %w", err)
		}
	}
	return nil
}
