package mcp

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/windoze95/cantinarr-server/internal/instance"
)

// Chat and external MCP use the existing durable approval queue. The proposal
// is data; an authenticated decision claims it before any remote write.
const (
	profileProposalStatusPending        = "pending"
	profileProposalStatusExecuting      = "executing"
	profileProposalStatusApplied        = "applied"
	profileProposalStatusRejected       = "rejected"
	profileProposalStatusSuperseded     = "superseded"
	profileProposalStatusExpired        = "expired"
	profileProposalStatusFailed         = "failed"
	profileProposalStatusOutcomeUnknown = "outcome_unknown"
)

const aiActionProposalTTL = 10 * time.Minute
const maxPendingAIActionProposals = 32

// profileProposalExecutingTimeout ages out a crash-interrupted approval
// as unconfirmed. A stale claim never becomes available to execute again.
const profileProposalExecutingTimeout = 15 * time.Minute

const maxProfileProposalTextBytes = 4 << 10

// ProfileChangeProposal is the public projection served to the app. Plan,
// hashes, and the instance fingerprint stay server-side.
type ProfileChangeProposal struct {
	ID              int64      `json:"id"`
	Status          string     `json:"status"`
	Service         string     `json:"service"`
	InstanceID      string     `json:"instance_id"`
	InstanceName    string     `json:"instance_name"`
	ProfileID       int        `json:"profile_id"`
	ProfileName     string     `json:"profile_name"`
	ActionKind      string     `json:"action_kind,omitempty"`
	Origin          CallOrigin `json:"origin"`
	ProposedByName  string     `json:"proposed_by_name"`
	SourceClient    string     `json:"source_client,omitempty"`
	Diff            []string   `json:"diff"`
	CreatedAt       string     `json:"created_at"`
	ExpiresAt       string     `json:"expires_at"`
	DecidedByName   string     `json:"decided_by_name,omitempty"`
	DecidedAt       string     `json:"decided_at,omitempty"`
	RejectNote      string     `json:"reject_note,omitempty"`
	ResultText      string     `json:"result_text,omitempty"`
	SettingChangeID *int64     `json:"setting_change_id,omitempty"`
	// CurrentStatus is set only by the detail read of a pending proposal:
	// "applicable" (live settings still match the stored hashes), "stale"
	// (they drifted; approval would refuse), or "unavailable" (the arr could
	// not be read).
	CurrentStatus string `json:"current_status,omitempty"`
}

// storedProfileProposal adds the server-only execution material.
type storedProfileProposal struct {
	ProfileChangeProposal
	ProposedBy       int64
	ProposerDeviceID string
	Plan             profileChangePlan
	ProfileHash      [32]byte
	DesiredHash      [32]byte
	CustomFormatHash [32]byte
	LanguageHash     [32]byte
	HasLanguageHash  bool
	InstanceBinding  instance.ArrSettingsFingerprint
	ExpiresAtTime    time.Time
	RequireSharedAI  bool
	ActionInput      json.RawMessage
}

type newProfileProposal struct {
	Origin           CallOrigin
	RequireSharedAI  bool
	ActionKind       string
	ActionInput      json.RawMessage
	ProposedBy       int64
	ProposerDeviceID string
	SourceClient     string
	Service          string
	InstanceID       string
	InstanceName     string
	ProfileID        int
	ProfileName      string
	Plan             profileChangePlan
	Diff             []string
	ProfileHash      [32]byte
	DesiredHash      [32]byte
	CustomFormatHash [32]byte
	LanguageHash     [32]byte
	HasLanguageHash  bool
	InstanceBinding  instance.ArrSettingsFingerprint
}

type profileProposalStore struct {
	db  *sql.DB
	now func() time.Time
}

// newProfileProposalStore returns nil for a nil database; every method
// nil-checks so a server without the ledger refuses parking instead of
// silently dropping proposals.
func newProfileProposalStore(database *sql.DB) *profileProposalStore {
	if database == nil {
		return nil
	}
	return &profileProposalStore{db: database, now: time.Now}
}

const profileProposalColumns = `p.id, p.status, p.service_type, p.instance_id, p.instance_name,
	p.profile_id, p.profile_name, p.proposed_by, p.proposer_device_id, p.source_client,
	p.plan_json, p.diff_json, p.profile_hash, p.desired_profile_hash, p.custom_format_hash,
	p.language_hash, p.has_language_hash, p.instance_binding,
	p.reject_note, p.result_text, p.setting_change_id,
	p.created_at, p.expires_at, p.decided_at,
	COALESCE(proposer.username, deleted_proposer.username, 'Administrator'),
	COALESCE(decider.username, deleted_decider.username, ''),
	p.origin, p.requires_shared_ai, p.action_kind, p.action_input`

const profileProposalJoins = ` FROM profile_change_proposals p
	LEFT JOIN users proposer ON proposer.id = p.proposed_by
	LEFT JOIN users decider ON decider.id = p.decided_by AND p.decided_by > 0
	LEFT JOIN deleted_users deleted_proposer ON deleted_proposer.id = p.proposed_by
	LEFT JOIN deleted_users deleted_decider ON deleted_decider.id = p.decided_by`

func (p storedProfileProposal) delegatedProfile() bool {
	return p.Origin == OriginExternalMCP && p.ActionKind == ""
}

// park replaces older previews of the same profile and coalesces identical
// requests for other actions. Callers hold the per-instance mutation lock.
func (s *profileProposalStore) park(p newProfileProposal) (storedProfileProposal, error) {
	if s == nil || s.db == nil {
		return storedProfileProposal{}, fmt.Errorf("profile change proposals are unavailable")
	}
	if p.ProposedBy <= 0 || p.ProposerDeviceID == "" {
		return storedProfileProposal{}, fmt.Errorf("profile change proposal is not bound to an authenticated proposer")
	}
	if p.Service == "" || p.InstanceID == "" || (p.ProfileID <= 0 && p.ActionKind == "") {
		return storedProfileProposal{}, fmt.Errorf("profile change proposal is missing its target")
	}
	s.sweep()
	planJSON, err := json.Marshal(p.Plan)
	if err != nil {
		return storedProfileProposal{}, fmt.Errorf("encode proposal plan: %w", err)
	}
	diffJSON, err := json.Marshal(p.Diff)
	if err != nil {
		return storedProfileProposal{}, fmt.Errorf("encode proposal diff: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return storedProfileProposal{}, err
	}
	defer tx.Rollback()
	if p.ActionKind != "" {
		var existing int64
		err := tx.QueryRow(`SELECT id FROM profile_change_proposals
			WHERE status='pending' AND expires_at > ? AND proposed_by=? AND proposer_device_id=?
			  AND origin=? AND requires_shared_ai=? AND service_type=? AND instance_id=?
			  AND action_kind=? AND profile_hash=? AND instance_binding=?
			ORDER BY id LIMIT 1`, s.now().UTC(), p.ProposedBy, p.ProposerDeviceID,
			p.Origin, boolToInt(p.RequireSharedAI), p.Service, p.InstanceID, p.ActionKind,
			hex.EncodeToString(p.ProfileHash[:]), p.InstanceBinding[:]).Scan(&existing)
		if err == nil {
			if err := tx.Commit(); err != nil {
				return storedProfileProposal{}, err
			}
			return s.get(existing)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return storedProfileProposal{}, err
		}
	}
	if _, err := tx.Exec(
		`UPDATE profile_change_proposals
		 SET status = ?, decided_at = CURRENT_TIMESTAMP,
		     result_text = 'Replaced by a newer proposal for the same profile.'
		 WHERE service_type = ? AND instance_id = ? AND profile_id = ? AND status = ?
		   AND ? = '' AND action_kind = '' AND origin = ?
		   AND (proposed_by = ? OR origin = 'external_mcp')`,
		profileProposalStatusSuperseded, p.Service, p.InstanceID, p.ProfileID, profileProposalStatusPending,
		p.ActionKind, p.Origin, p.ProposedBy,
	); err != nil {
		return storedProfileProposal{}, fmt.Errorf("supersede pending proposal: %w", err)
	}
	var pendingCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM profile_change_proposals WHERE proposed_by = ? AND status = 'pending'`, p.ProposedBy).Scan(&pendingCount); err != nil {
		return storedProfileProposal{}, err
	}
	if pendingCount >= maxPendingAIActionProposals {
		return storedProfileProposal{}, fmt.Errorf("too many actions are awaiting review; decide an existing proposal first")
	}
	expiresAt := s.now().UTC().Add(aiActionProposalTTL)
	res, err := tx.Exec(
		`INSERT INTO profile_change_proposals
		   (proposed_by, proposer_device_id, source_client, service_type, instance_id, instance_name,
		    profile_id, profile_name, plan_json, diff_json,
		    profile_hash, desired_profile_hash, custom_format_hash, language_hash, has_language_hash,
		    instance_binding, expires_at, origin, requires_shared_ai, action_kind, action_input)
		 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		 WHERE EXISTS (SELECT 1 FROM users WHERE id = ?)`,
		p.ProposedBy, p.ProposerDeviceID, truncateProposalText(p.SourceClient), p.Service, p.InstanceID, p.InstanceName,
		p.ProfileID, p.ProfileName, string(planJSON), string(diffJSON),
		hex.EncodeToString(p.ProfileHash[:]), hex.EncodeToString(p.DesiredHash[:]),
		hex.EncodeToString(p.CustomFormatHash[:]), hex.EncodeToString(p.LanguageHash[:]), boolToInt(p.HasLanguageHash),
		p.InstanceBinding[:], expiresAt, p.Origin, boolToInt(p.RequireSharedAI), p.ActionKind, string(p.ActionInput), p.ProposedBy,
	)
	if err != nil {
		return storedProfileProposal{}, fmt.Errorf("insert profile change proposal: %w", err)
	}
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return storedProfileProposal{}, ErrToolAuthorization
	}
	id, err := res.LastInsertId()
	if err != nil {
		return storedProfileProposal{}, fmt.Errorf("insert profile change proposal id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return storedProfileProposal{}, err
	}
	return s.get(id)
}

// get returns one proposal with its server-only execution material.
func (s *profileProposalStore) get(id int64) (storedProfileProposal, error) {
	if s == nil || s.db == nil {
		return storedProfileProposal{}, fmt.Errorf("profile change proposals are unavailable")
	}
	row := s.db.QueryRow(`SELECT `+profileProposalColumns+profileProposalJoins+` WHERE p.id = ?`, id)
	return scanProfileProposal(row)
}

// list returns proposals newest-first: pending only by default, or the full
// recent history for status "all". The expiry sweep runs first so a listing
// never shows a proposal approval would refuse as expired.
func (s *profileProposalStore) list(status string) ([]storedProfileProposal, error) {
	return s.listFor(status, 0)
}

func (s *profileProposalStore) listFor(status string, actorID int64, includeActions ...bool) ([]storedProfileProposal, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("profile change proposals are unavailable")
	}
	s.sweep()
	query := `SELECT ` + profileProposalColumns + profileProposalJoins + `
		WHERE ((p.origin = 'external_mcp' AND p.action_kind = '') OR
		       (? > 0 AND p.proposed_by = ? AND (p.action_kind = '' OR ?)))`
	args := []any{actorID, actorID, len(includeActions) > 0 && includeActions[0]}
	if status != "all" {
		query += ` AND p.status = ?`
		args = append(args, profileProposalStatusPending)
	}
	query += ` ORDER BY p.id DESC LIMIT 200`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("list profile change proposals: %w", err)
	}
	defer rows.Close()
	// Collect fully before any further DB work: the pool is a single
	// connection, so issuing a query inside an open cursor deadlocks.
	var out []storedProfileProposal
	for rows.Next() {
		p, err := scanProfileProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// claimExecuting moves one pending proposal to executing. The rows-affected
// count is the verdict: 0 means another decision won.
func (s *profileProposalStore) claimExecuting(id, decider int64) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("profile change proposals are unavailable")
	}
	res, err := s.db.Exec(
		`UPDATE profile_change_proposals
		 SET status = ?, executing_at = CURRENT_TIMESTAMP, decided_by = ?
		 WHERE id = ? AND status = ? AND expires_at > ?
		   AND EXISTS (SELECT 1 FROM users WHERE id = proposed_by)
		   AND EXISTS (SELECT 1 FROM users WHERE id = ?)`,
		profileProposalStatusExecuting, decider, id, profileProposalStatusPending, s.now().UTC(), decider,
	)
	if err != nil {
		return false, fmt.Errorf("claim profile change proposal: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim profile change proposal rows: %w", err)
	}
	return n == 1, nil
}

// release returns an executing proposal to pending after a transient failure
// (arr unreachable, authorization refused, tool disabled) — nothing about the
// proposal itself was disproven. Safe against the one-pending-per-profile
// index because park and approval serialize on the instance mutation lock.
func (s *profileProposalStore) release(id int64) {
	if s == nil || s.db == nil {
		return
	}
	_, _ = s.db.Exec(
		`UPDATE profile_change_proposals SET status = ?, executing_at = NULL, decided_by = 0
		 WHERE id = ? AND status = ?`,
		profileProposalStatusPending, id, profileProposalStatusExecuting,
	)
}

// markApplied finishes an executing proposal after the verified write and
// links the durable configuration-history record.
func (s *profileProposalStore) markApplied(id, decidedBy, settingChangeID int64) error {
	return s.finishExecuting(id, profileProposalStatusApplied, decidedBy, "", &settingChangeID)
}

// markFailed finishes an executing proposal terminally: positive drift proof,
// a failed write, or an unknowable outcome. The text is the admin-facing
// explanation.
func (s *profileProposalStore) markFailed(id, decidedBy int64, text string) error {
	return s.finishExecuting(id, profileProposalStatusFailed, decidedBy, text, nil)
}

func (s *profileProposalStore) finishExecuting(id int64, status string, decidedBy int64, text string, settingChangeID *int64) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("profile change proposals are unavailable")
	}
	res, err := s.db.Exec(
		`UPDATE profile_change_proposals
		 SET status = ?, decided_by = ?, decided_at = CURRENT_TIMESTAMP,
		     result_text = ?, setting_change_id = ?, executing_at = NULL
		 WHERE id = ? AND status = ?`,
		status, decidedBy, truncateProposalText(text), settingChangeID, id, profileProposalStatusExecuting,
	)
	if err != nil {
		return fmt.Errorf("finish profile change proposal: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("profile change proposal outcome was already decided")
	}
	return nil
}

// reject declines a pending proposal without touching the arr.
func (s *profileProposalStore) reject(id, decidedBy int64, note string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("profile change proposals are unavailable")
	}
	res, err := s.db.Exec(
		`UPDATE profile_change_proposals
		 SET status = ?, decided_by = ?, decided_at = CURRENT_TIMESTAMP, reject_note = ?
		 WHERE id = ? AND status = ? AND expires_at > ?`,
		profileProposalStatusRejected, decidedBy, truncateProposalText(note), id, profileProposalStatusPending, s.now().UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("reject profile change proposal: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("reject profile change proposal rows: %w", err)
	}
	return n == 1, nil
}

// pendingCount reports how many proposals await a decision, after sweeping
// expiries — it feeds the app's attention-menu badge, so a count that
// includes already-expired rows would page an admin toward an empty screen.
func (s *profileProposalStore) pendingCount() (int, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("profile change proposals are unavailable")
	}
	s.sweep()
	var count int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM profile_change_proposals WHERE status = ? AND origin = 'external_mcp' AND action_kind = ''`,
		profileProposalStatusPending,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count pending profile change proposals: %w", err)
	}
	return count, nil
}

// sourceClientName reads the proposing device's display name ("MCP: Claude
// Desktop") for the proposal record. Denormalized on purpose: the parked
// value documents what proposed the change even if the device row is later
// renamed or revoked. Best-effort — a miss is an empty string.
func (s *profileProposalStore) sourceClientName(deviceID string) string {
	if s == nil || s.db == nil || deviceID == "" {
		return ""
	}
	var name string
	if err := s.db.QueryRow(`SELECT device_name FROM devices WHERE id = ?`, deviceID).Scan(&name); err != nil {
		return ""
	}
	return name
}

// sweep expires overdue pending proposals and fails approvals a crash
// interrupted mid-write. Best-effort by design: a sweep failure must never
// block the read or park it piggybacks on.
func (s *profileProposalStore) sweep() {
	if s == nil || s.db == nil {
		return
	}
	now := s.now().UTC()
	_, _ = s.db.Exec(
		`UPDATE profile_change_proposals
		 SET status = ?, decided_at = CURRENT_TIMESTAMP,
		     result_text = 'Expired before any admin decided.'
		 WHERE status = ? AND expires_at <= ?`,
		profileProposalStatusExpired, profileProposalStatusPending, now,
	)
	_, _ = s.db.Exec(
		`UPDATE profile_change_proposals
		 SET status = ?, decided_at = CURRENT_TIMESTAMP, executing_at = NULL,
		     result_text = 'The approval was interrupted. Check the service and configuration history before trying again.'
		 WHERE status = ? AND executing_at <= ?`,
		profileProposalStatusOutcomeUnknown, profileProposalStatusExecuting, now.Add(-profileProposalExecutingTimeout),
	)
}

type profileProposalScanner interface {
	Scan(dest ...any) error
}

func scanProfileProposal(row profileProposalScanner) (storedProfileProposal, error) {
	var (
		p                                                  storedProfileProposal
		planJSON, diffJSON                                 string
		profileHash, desiredHash, formatHash, languageHash string
		hasLanguage                                        int
		binding                                            []byte
		settingChangeID                                    sql.NullInt64
		createdAt, expiresAt                               time.Time
		decidedAt                                          sql.NullTime
		proposerName, deciderName                          string
		actionInput                                        string
	)
	err := row.Scan(
		&p.ID, &p.Status, &p.Service, &p.InstanceID, &p.InstanceName,
		&p.ProfileID, &p.ProfileName, &p.ProposedBy, &p.ProposerDeviceID, &p.SourceClient,
		&planJSON, &diffJSON, &profileHash, &desiredHash, &formatHash,
		&languageHash, &hasLanguage, &binding,
		&p.RejectNote, &p.ResultText, &settingChangeID,
		&createdAt, &expiresAt, &decidedAt,
		&proposerName, &deciderName, &p.Origin, &p.RequireSharedAI, &p.ActionKind, &actionInput,
	)
	if err != nil {
		return storedProfileProposal{}, err
	}
	if err := json.Unmarshal([]byte(planJSON), &p.Plan); err != nil {
		return storedProfileProposal{}, fmt.Errorf("decode proposal plan: %w", err)
	}
	if err := json.Unmarshal([]byte(diffJSON), &p.Diff); err != nil {
		return storedProfileProposal{}, fmt.Errorf("decode proposal diff: %w", err)
	}
	for _, h := range []struct {
		src string
		dst *[32]byte
	}{{profileHash, &p.ProfileHash}, {desiredHash, &p.DesiredHash}, {formatHash, &p.CustomFormatHash}, {languageHash, &p.LanguageHash}} {
		decoded, err := hex.DecodeString(h.src)
		if err != nil || len(decoded) != len(h.dst) {
			return storedProfileProposal{}, fmt.Errorf("decode proposal hash")
		}
		copy(h.dst[:], decoded)
	}
	if len(binding) != len(p.InstanceBinding) {
		return storedProfileProposal{}, fmt.Errorf("decode proposal instance binding")
	}
	copy(p.InstanceBinding[:], binding)
	p.HasLanguageHash = hasLanguage != 0
	p.ActionInput = json.RawMessage(actionInput)
	p.ProposedByName = proposerName
	p.DecidedByName = deciderName
	p.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	p.ExpiresAt = expiresAt.UTC().Format(time.RFC3339)
	p.ExpiresAtTime = expiresAt.UTC()
	if decidedAt.Valid {
		p.DecidedAt = decidedAt.Time.UTC().Format(time.RFC3339)
	}
	if settingChangeID.Valid {
		id := settingChangeID.Int64
		p.SettingChangeID = &id
	}
	return p, nil
}

// executionProposal reconstructs the in-memory proposal shape the shared
// mutation helpers take, so approval and the in-app apply exercise the exact
// same drift checks and verified write.
func (p storedProfileProposal) executionProposal() profileChangeProposal {
	return profileChangeProposal{
		Service:            p.Service,
		InstanceID:         p.InstanceID,
		InstanceBinding:    p.InstanceBinding,
		ProfileID:          p.ProfileID,
		ProfileName:        p.ProfileName,
		ProfileHash:        p.ProfileHash,
		DesiredProfileHash: p.DesiredHash,
		CustomFormatHash:   p.CustomFormatHash,
		LanguageHash:       p.LanguageHash,
		HasLanguageHash:    p.HasLanguageHash,
		Plan:               p.Plan.clone(),
		Diff:               append([]string(nil), p.Diff...),
	}
}

func truncateProposalText(text string) string {
	if len(text) > maxProfileProposalTextBytes {
		return text[:maxProfileProposalTextBytes]
	}
	return text
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
