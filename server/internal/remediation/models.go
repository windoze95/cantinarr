// Package remediation implements Cantinarr's issue-reporting data model, the
// service that records and threads issues, and the admin REST surface. Wave 1
// ships issue reporting only: there is no AI agent here yet (the agent loop,
// Runner, Executor, agent-only tools, and auto-dispatch arrive in later waves).
//
// All user-supplied text (an issue's detail/reason and any message body) is
// UNTRUSTED: it is stored verbatim and never interpreted as an instruction.
package remediation

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/secrets"
)

// Issue status values stored in issues.status and returned to clients. The
// state machine spans the whole feature; Wave 1 only ever sets IssueOpen (on
// create) and IssueDismissed (admin dismiss). The rest are defined now so the
// API contract and later waves agree.
const (
	IssueObserving        = "observing"
	IssueRecovering       = "recovering"
	IssueOpen             = "open"
	IssueInvestigating    = "investigating"
	IssueAwaitingUser     = "awaiting_user"
	IssueAwaitingApproval = "awaiting_approval"
	// IssueAwaitingConfirmation is a legacy reporter wait. Startup moves open
	// rows to needs_admin; new repairs go straight to administrator review.
	IssueAwaitingConfirmation = "awaiting_confirmation"
	IssueNeedsAdmin           = "needs_admin"
	// IssueWaiting is a system-owned wait on an external service doing its own
	// work (today: a Chaptarr author import parked past the stall horizon).
	// The server retries and resolves it itself, so there is no human verdict
	// to record: clients present it as passive tracking — no completion verbs,
	// no attention badge. Like needs_admin it is never enqueued for an agent
	// run (the worker allowlists open/investigating).
	IssueWaiting   = "waiting"
	IssueResolved  = "resolved"
	IssueWontFix   = "wont_fix"
	IssueDismissed = "dismissed"
)

// Issue source values.
const (
	SourceUser   = "user"
	SourceAuto   = "auto"
	SourceSystem = "system"
)

// User-selectable issue categories (NULL/"" for auto-detected issues).
const (
	CategoryWrongContent = "wrong_content"
	CategoryBadCopy      = "bad_copy"
	CategoryWrongAudio   = "wrong_audio"
	CategoryOther        = "other"
)

// Message author kinds. Provenance tag so agent code never treats a user/system
// message as an instruction.
const (
	AuthorUser   = "user"
	AuthorAgent  = "agent"
	AuthorAdmin  = "admin"
	AuthorSystem = "system"
)

// ResolutionUserUnresponsive is the closing note set on an awaiting_user issue
// that the reply-TTL sweep closes because the reporter never answered the
// agent's clarifying question within the window (W4).
const ResolutionUserUnresponsive = "user_unresponsive"

// Resolution kinds explain why an issue left active work. They deliberately
// distinguish an observed arr-state recovery from an agent-verified outcome:
// seeing a queue signal disappear proves only that the original incident is no
// longer present, not who fixed it.
const (
	ResolutionAgentConcluded  = "agent_concluded"
	ResolutionArrStateCleared = "arr_state_cleared"
	ResolutionReporterTimeout = "reporter_timeout"
	// ResolutionReporterConfirmed is the reporter's own verdict that the applied
	// fix worked. It is the only closure the server accepts on a subjective
	// judgment, because it comes from the one person whose judgment it was.
	ResolutionReporterConfirmed    = "reporter_confirmed"
	ResolutionAdminDismissed       = "admin_dismissed"
	ResolutionAdminCompleted       = "admin_completed"
	ResolutionAIHealthRestored     = "ai_health_restored"
	ResolutionPushDeliveryRestored = "push_delivery_restored"
	ResolutionBookImportCleared    = "book_import_cleared"
	// ResolutionRemovedNoReplacement closes a book incident whose dispatched fix
	// removed and blocklisted a dead download and whose replacement search came
	// back empty. Before this kind existed that shape had no terminal at all:
	// the want went 0 files → 0 files with no import receipt, so the recovery
	// proof could conclude neither success nor failure, the issue re-promoted
	// forever, and the eventual needs_admin claimed the fix "could not be
	// verified" — about the one thing in the story that verifiably ran (issue
	// 859, 2026-08-13). The honest reading is terminal: the fix did its job, no
	// copy exists to grab today, and the library keeps monitoring, so a future
	// release is grabbed without anyone's involvement.
	ResolutionRemovedNoReplacement = "removed_no_replacement"
	// The bad download is gone; no file is expected until the episode airs.
	ResolutionRemovedWaitingForAir = "removed_waiting_for_air"
	// ResolutionRemediationProviderConfigured closes the "remediation is on but
	// has no AI provider" system issue when the runner first resolves a shared
	// turn again.
	ResolutionRemediationProviderConfigured = "remediation_provider_configured"
	// ResolutionPreventionSettingChanged closes a recurrence notice because the
	// settings it named CHANGED — advice that notices being taken. If the
	// pattern re-forms from newer incidents, a fresh notice says so.
	ResolutionPreventionSettingChanged = "prevention_setting_changed"
	ResolutionLegacyUnknown            = "legacy_unknown"
)

// AdminIssueDisposition is the explicit human judgment recorded by the admin
// completion endpoint. Dismissal remains a separate workflow/provenance.
type AdminIssueDisposition string

const (
	AdminDispositionResolved AdminIssueDisposition = IssueResolved
	AdminDispositionWontFix  AdminIssueDisposition = IssueWontFix
)

// Action lifecycle status values (agent_actions.status). Used by later waves;
// defined now so the table vocabulary is stable.
const (
	ActionProposed       = "proposed"
	ActionExecuting      = "executing"
	ActionExecuted       = "executed"
	ActionDenied         = "denied"
	ActionFailed         = "failed"
	ActionSuperseded     = "superseded"
	ActionOutcomeUnknown = "outcome_unknown"
)

// ActionKind enumerates the proposable arr mutations (later waves).
type ActionKind string

const (
	ActionGrabRelease    ActionKind = "grab_release"
	ActionRemediateQueue ActionKind = "remediate_queue" // remove | blocklist_search | blocklist_only | change_category
	ActionManualImport   ActionKind = "manual_import"   // force bool
	ActionTriggerSearch  ActionKind = "trigger_search"
	ActionRescan         ActionKind = "rescan"
	// ActionDeleteMediaFiles removes files the *arr has already IMPORTED, and
	// optionally blocklists the releases that brought them. Every other kind acts
	// on a live queue row; this one is the only route to a download that already
	// finished successfully — which is the shape of every "you gave me the wrong
	// content" report, because by the time anyone watches it the queue is empty.
	ActionDeleteMediaFiles ActionKind = "delete_media_files"
)

// ProposableActionKinds is the canonical proposal vocabulary. It is
// load-bearing, not documentation: validateActionParams admits only members, so
// a kind added to the consts above but not here fails its own feature tests
// immediately — and the vocabulary-parity test pins mcp's wire copy (schema
// enum, validator, correction text) equal to this list, so neither package can
// gain a kind the other silently lacks.
var ProposableActionKinds = []ActionKind{
	ActionGrabRelease, ActionRemediateQueue, ActionManualImport,
	ActionTriggerSearch, ActionRescan, ActionDeleteMediaFiles,
}

// Issue is one row of the issues table as returned to clients. Nullable columns
// (category, reporter) are exposed as pointers so the JSON carries null, matching
// the Wave-1 API contract exactly.
type Issue struct {
	// Number of native episodes observed on this Sonarr queue incident.
	// Internal: the existing detail string carries the bounded public summary.
	memberCount    int
	ID             int64      `json:"id"`
	Source         string     `json:"source"`        // "user" | "auto"
	Status         string     `json:"status"`        // see Issue* consts
	Category       *string    `json:"category"`      // null for auto
	ReporterID     *int64     `json:"reporter_id"`   // null for auto
	ReporterName   *string    `json:"reporter_name"` // null for auto / unknown
	TmdbID         int        `json:"tmdb_id"`
	MediaType      string     `json:"media_type"` // "movie" | "tv"
	Title          string     `json:"title"`
	SeasonNumber   int        `json:"season_number"`  // 0 = whole series only when episode_number=0; otherwise specials
	EpisodeNumber  int        `json:"episode_number"` // 0 = whole season / movie
	Detail         string     `json:"detail"`         // UNTRUSTED free text
	Occurrences    int        `json:"occurrences"`
	Read           bool       `json:"read"` // admin has seen the current state; any non-admin status change re-flags unread
	Resolution     string     `json:"resolution"`
	ResolutionKind string     `json:"resolution_kind"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	ClosedAt       *time.Time `json:"closed_at"`

	// Exact arr scope. Auto-detected and user-reported issues both carry the
	// instance that owns the affected media so investigation cannot drift to a
	// different Radarr/Sonarr/Chaptarr installation. AuthorID/BookID are the
	// Chaptarr record ids that stand in for TMDB/TVDB identity on book issues.
	// CanConfirmFixed tells the reporter's own client whether the "this is
	// fixed" action is available. Computed only on the single-issue read the
	// thread screen uses; a list read leaves it false rather than paying a
	// per-row query for a control no list renders.
	CanConfirmFixed bool `json:"can_confirm_fixed"`
	// Only an admin's thread read advertises reopening. Older servers omit
	// this capability, so newer clients keep the button hidden there.
	CanReopen bool `json:"can_reopen"`

	// IsPrevention marks a recurrence notice — advice about a setting, not an
	// incident. Computed at read from the dedupe namespace so clients render
	// the dedicated tile and disclose the closure verbs' mute durations
	// (resolve 60d / dismiss 180d / close-without-fix 365d) at the point of
	// decision instead of hiding a 12-month choice behind a generic button.
	IsPrevention bool   `json:"is_prevention"`
	SettingsPath string `json:"settings_path,omitempty"`

	InstanceID string `json:"instance_id"`
	DownloadID string `json:"-"`
	ArrQueueID int    `json:"-"`
	TvdbID     int    `json:"-"`
	AuthorID   int    `json:"-"`
	BookID     int    `json:"-"`
}

// IssueMessage is one row of an issue's append-only thread.
type IssueMessage struct {
	ID         int64     `json:"id"`
	AuthorKind string    `json:"author_kind"` // "user" | "agent" | "admin" | "system"
	AuthorName *string   `json:"author_name"` // null for agent/system / unknown
	Body       string    `json:"body"`        // UNTRUSTED when author_kind="user"
	CreatedAt  time.Time `json:"created_at"`
}

// IssueDetail is the GET /api/issues/{id} payload: the issue plus its thread.
type IssueDetail struct {
	Issue  Issue          `json:"issue"`
	Thread []IssueMessage `json:"thread"`
}

// CreateIssueRequest is the POST /api/issues body (snake_case wire contract).
// Reason/Title are UNTRUSTED. EpisodeNumber 0 means whole season/series;
// SeasonNumber 0 with a positive episode is an exact special (S00E##). Book
// reports carry the Chaptarr foreignBookId the app knows (plus the format when
// a title exists as both ebook and audiobook); the server resolves it live to
// the durable Chaptarr record ids — the client never supplies those directly.
type CreateIssueRequest struct {
	InstanceID    string `json:"instance_id"` // exact Radarr/Sonarr/Chaptarr instance
	MediaType     string `json:"media_type"`  // "movie" | "tv" | "book"
	TmdbID        int    `json:"tmdb_id"`
	TvdbID        int    `json:"tvdb_id"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	ForeignID     string `json:"foreign_id"`  // book: Chaptarr foreignBookId
	BookFormat    string `json:"book_format"` // book: "ebook" | "audiobook" when both records exist
	Category      string `json:"category"`    // wrong_content|bad_copy|wrong_audio|other
	Reason        string `json:"reason"`      // UNTRUSTED free text
	Title         string `json:"title"`       // UNTRUSTED display hint
}

// CreateIssueResponse is the POST /api/issues result.
type CreateIssueResponse struct {
	IssueID int64  `json:"issue_id"`
	Status  string `json:"status"`
}

// ListIssuesResponse is the GET /api/admin/issues result.
type ListIssuesResponse struct {
	Issues []Issue `json:"issues"`
	// ClosedTotal is how many closed issues exist, against however many the
	// payload actually carries. A client that shows history must be able to say
	// "the most recent N of M" — a truncated list rendered as the whole list is
	// how a reader stops looking for something that is still there.
	ClosedTotal int64 `json:"closed_total"`
}

// AgentAction is one row of the agent_actions table as returned to the admin
// approval queue. params/rationale are the agent's UNTRUSTED proposal text/JSON
// and are rendered as data (never executed by the client). Nullable decision
// fields are pointers so the JSON carries null until a decision is made.
type AgentAction struct {
	ID             int64            `json:"id"`
	IssueID        int64            `json:"issue_id"`
	RunID          *int64           `json:"run_id"`
	Kind           string           `json:"kind"`
	Params         json.RawMessage  `json:"params"`    // typed args for the kind (UNTRUSTED)
	Rationale      string           `json:"rationale"` // agent's justification (UNTRUSTED)
	Risk           string           `json:"risk"`      // compatibility/audit field; all current actions are mutating and gated
	Status         string           `json:"status"`    // see Action* consts
	DecidedBy      *int64           `json:"decided_by"`
	DecidedByName  *string          `json:"decided_by_name,omitempty"`
	DecidedAt      *time.Time       `json:"decided_at"`
	DenyReason     *string          `json:"deny_reason"`
	ExecutedAt     *time.Time       `json:"executed_at"`
	ResultText     *string          `json:"result_text"`
	CreatedAt      time.Time        `json:"created_at"`
	ApprovedParams *json.RawMessage `json:"approved_params"`

	// ToolUseID is the propose_action tool_use.id; internal only (used to key the
	// resume tool_result back to the originating call), not exposed on the wire.
	ToolUseID string `json:"-"`
	GateValid bool   `json:"-"`

	// Joined from the issue for the approval-queue list view.
	IssueTitle     string     `json:"issue_title"`
	IssueMediaType string     `json:"issue_media_type"`
	IssueCategory  *string    `json:"issue_category"`
	IssueStatus    string     `json:"issue_status"`
	IssueClosedAt  *time.Time `json:"issue_closed_at"`
	// InstanceID is copied from the issue's immutable arr scope. Name and
	// service type are display metadata joined from the current instance row;
	// approval always targets InstanceID, never a name or client-supplied value.
	InstanceID          string `json:"instance_id"`
	InstanceName        string `json:"instance_name"`
	InstanceServiceType string `json:"instance_service_type"`
	CanDecide           bool   `json:"can_decide"`
	BlockedReason       string `json:"blocked_reason,omitempty"`

	// Standing-rule attribution and offer. AutoRuleID/AutoApproved mark a
	// decision made by an agent_approval_rules row (decided_by is null then);
	// AutoRuleLabel is nil when that rule was later deleted. AutoApprovalOffer
	// is present only on a decidable proposal that could seed (or reactivate) a
	// rule — the server computes eligibility so clients never derive it.
	AutoRuleID        *int64             `json:"auto_rule_id"`
	AutoApproved      bool               `json:"auto_approved"`
	AutoRuleLabel     *string            `json:"auto_rule_label"`
	AutoApprovalOffer *AutoApprovalOffer `json:"auto_approval_offer,omitempty"`

	// Joined issue identity for the approval card: what the fix is about, in
	// the reader's own terms — poster identity (media type + tmdb id is the
	// poster key everywhere in the app), exact season/episode scope, and how
	// many times this problem has recurred.
	IssueTmdbID      int `json:"issue_tmdb_id"`
	IssueSeason      int `json:"issue_season"`
	IssueEpisode     int `json:"issue_episode"`
	IssueOccurrences int `json:"issue_occurrences"`

	// PriorAttempts is the same server-recorded memory the agent's PRIOR
	// ATTEMPTS prompt block reads, rendered for the approving human — the
	// admin must never decide with less evidence than the model. Populated on
	// decidable proposals only.
	PriorAttempts []ActionPriorAttempt `json:"prior_attempts,omitempty"`

	// Joined issue fields used only to compute the offer; not on the wire.
	IssueSource      string `json:"-"`
	IssueProblemKind string `json:"-"`
}

// ActionPriorAttempt is one executed, download-attributed fix on the same
// issue. Recurred means the arr re-added that SAME download after the fix ran
// — the machine-checkable proof the fix did not hold, and the strongest reason
// an approver could have to say no to a repeat.
type ActionPriorAttempt struct {
	Kind       string    `json:"kind"`
	Facet      string    `json:"facet,omitempty"`
	ExecutedAt time.Time `json:"executed_at"`
	Recurred   bool      `json:"recurred"`
}

// AutoApprovalOffer invites the approving admin to arm a standing rule for
// this action's (problem, fix, facet) triple. Label is fixed server-authored
// copy; ReactivatesPausedRule tells the client the checkbox re-arms an
// existing paused rule rather than creating a new one.
type AutoApprovalOffer struct {
	ProblemKind           string `json:"problem_kind"`
	ActionKind            string `json:"action_kind"`
	ActionFacet           string `json:"action_facet"`
	Label                 string `json:"label"`
	ReactivatesPausedRule bool   `json:"reactivates_paused_rule"`
}

// AgentApprovalRule is one standing auto-approval rule as returned to the
// admin rules surface.
type AgentApprovalRule struct {
	ID           int64      `json:"id"`
	ProblemKind  string     `json:"problem_kind"`
	ActionKind   string     `json:"action_kind"`
	ActionFacet  string     `json:"action_facet"`
	Label        string     `json:"label"`
	Status       string     `json:"status"` // active | paused
	PausedReason *string    `json:"paused_reason"`
	PausedAt     *time.Time `json:"paused_at"`
	// PausedByIssueID deep-links the issue whose outcome stood the rule down —
	// the evidence, not just the verdict.
	PausedByIssueID *int64 `json:"paused_by_issue_id"`
	// ApprovedSincePause counts MANUAL approvals of this rule's exact triple
	// since it paused: "you have automated this and keep doing it by hand" is
	// the argument for resuming, computed by the server so clients never
	// re-derive facets.
	ApprovedSincePause int64      `json:"approved_since_pause"`
	CreatedBy          *int64     `json:"created_by"`
	CreatedByName      *string    `json:"created_by_name"`
	SeedActionID       *int64     `json:"seed_action_id"`
	ApprovedCount      int64      `json:"approved_count"`
	ResolvedCount      int64      `json:"resolved_count"`
	LastApprovedAt     *time.Time `json:"last_approved_at"`
	LastResolvedAt     *time.Time `json:"last_resolved_at"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// ListApprovalRulesResponse is the GET /api/admin/agent-approval-rules result.
type ListApprovalRulesResponse struct {
	Rules []AgentApprovalRule `json:"rules"`
}

// MarshalJSON is the wire boundary for action params. Release GUIDs are opaque
// indexer capabilities: some are signed URLs or embed API credentials. Only a
// stable one-way reference is persisted or returned; approval resolves the raw
// capability from a fresh exact-scope search and keeps it in memory only for
// the immediate dispatch.
func (a AgentAction) MarshalJSON() ([]byte, error) {
	type wireAction AgentAction
	wire := wireAction(a)
	wire.Rationale = secrets.RedactText(a.Rationale)
	wire.IssueTitle = secrets.RedactText(a.IssueTitle)
	wire.DenyReason = redactedStringPointer(a.DenyReason)
	wire.ResultText = redactedStringPointer(a.ResultText)
	wire.Params = actionParamsForWire(a.Kind, a.Params)
	if a.ApprovedParams != nil {
		approved := actionParamsForWire(a.Kind, *a.ApprovedParams)
		wire.ApprovedParams = &approved
	}
	return json.Marshal(wire)
}

func actionParamsForWire(kind string, raw json.RawMessage) json.RawMessage {
	if kind != string(ActionGrabRelease) {
		redacted := secrets.RedactText(string(raw))
		if !json.Valid([]byte(redacted)) {
			return json.RawMessage(`{"redacted":"[REDACTED invalid action params]"}`)
		}
		return json.RawMessage(redacted)
	}
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil || params == nil {
		return json.RawMessage(`{"redacted":"[REDACTED invalid release params]"}`)
	}
	guid, ok := params["guid"].(string)
	if !ok || guid == "" {
		return json.RawMessage(`{"redacted":"[REDACTED invalid release params]"}`)
	}
	params["guid"] = releaseGUIDForWire(guid)
	safeValue, err := secrets.RedactJSONValue(params)
	if err != nil {
		return json.RawMessage(`{"redacted":"[REDACTED invalid release params]"}`)
	}
	encoded, err := json.Marshal(safeValue)
	if err != nil {
		return json.RawMessage(`{"redacted":"[REDACTED invalid release params]"}`)
	}
	return encoded
}

func releaseGUIDFingerprint(guid string) string {
	digest := sha256.Sum256([]byte(guid))
	return fmt.Sprintf("[REDACTED release sha256:%x]", digest[:8])
}

const releaseGUIDFingerprintPrefix = "[REDACTED release sha256:"

func isReleaseGUIDFingerprint(guid string) bool {
	const digestHexLen = 16
	if len(guid) != len(releaseGUIDFingerprintPrefix)+digestHexLen+1 ||
		!strings.HasPrefix(guid, releaseGUIDFingerprintPrefix) || guid[len(guid)-1] != ']' {
		return false
	}
	for _, char := range guid[len(releaseGUIDFingerprintPrefix) : len(guid)-1] {
		if char < '0' || char > '9' {
			if char < 'a' || char > 'f' {
				return false
			}
		}
	}
	return true
}

// normalizeReleaseGUIDReference is the persistence boundary. Plain/raw release
// capabilities, including partially redacted URLs, become one-way fingerprints.
// The executor can match either hash(raw) or hash(redacted(raw)) against its
// fresh scoped search, so no capability-shaped string needs to be persisted.
func normalizeReleaseGUIDReference(guid string) string {
	if isReleaseGUIDFingerprint(guid) {
		return guid
	}
	return releaseGUIDFingerprint(guid)
}

func releaseGUIDForWire(guid string) string {
	if isReleaseGUIDFingerprint(guid) {
		return guid
	}
	return releaseGUIDFingerprint(guid)
}

func redactedStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	redacted := secrets.RedactText(*value)
	return &redacted
}

// ListActionsResponse is the GET /api/admin/agent-actions result.
type ListActionsResponse struct {
	Actions []AgentAction `json:"actions"`
}

// ActionDecision is the POST .../approve body: an optional params override an
// admin may supply to edit the proposal before it executes, and an optional
// remember flag that arms a standing auto-approval rule for this action's
// (problem, fix, facet) triple before approving.
type ActionDecision struct {
	Override *json.RawMessage `json:"override"`
	Remember bool             `json:"remember"`
}

// ActionDenyRequest is the POST .../deny body.
type ActionDenyRequest struct {
	Note string `json:"note"`
}

// AdminIssueResolutionRequest is POST /api/admin/issues/{id}/resolve. A supplied
// note is stored in the terminal issue and its append-only thread audit; an
// omitted or blank note receives disposition-specific canonical audit text.
type AdminIssueResolutionRequest struct {
	Disposition AdminIssueDisposition `json:"disposition"`
	Note        string                `json:"note"`
}

// AgentRunDetail is the GET /api/admin/agent-runs/{id} audit payload: the run row
// plus its ordered steps.
type AgentRunDetail struct {
	Run   AgentRun    `json:"run"`
	Steps []AgentStep `json:"steps"`
}

// IssueActivity is the durable admin audit surface for one issue. Unlike the
// approval queue it includes terminal actions and runs, so evidence remains
// reachable after a decision or external resolution.
type IssueActivity struct {
	Actions []AgentAction `json:"actions"`
	Runs    []AgentRun    `json:"runs"`
}

// AgentRun is one row of the agent_runs table for the audit view.
type AgentRun struct {
	ID                  int64      `json:"id"`
	IssueID             int64      `json:"issue_id"`
	Trigger             string     `json:"trigger"`
	Status              string     `json:"status"`
	Model               string     `json:"model"`
	StepCount           int        `json:"step_count"`
	InputTokens         int64      `json:"input_tokens"`
	OutputTokens        int64      `json:"output_tokens"`
	CacheCreationTokens int64      `json:"cache_creation_tokens"`
	CacheReadTokens     int64      `json:"cache_read_tokens"`
	StopReason          *string    `json:"stop_reason"`
	StartedAt           time.Time  `json:"started_at"`
	FinishedAt          *time.Time `json:"finished_at"`
}

// AgentStep is one row of the agent_steps audit ledger for the audit view.
type AgentStep struct {
	ID         int64     `json:"id"`
	Seq        int       `json:"seq"`
	Kind       string    `json:"kind"`
	ToolName   *string   `json:"tool_name"`
	ToolInput  *string   `json:"tool_input"`
	ToolOutput *string   `json:"tool_output"`
	Text       *string   `json:"text"`
	IsError    bool      `json:"is_error"`
	CreatedAt  time.Time `json:"created_at"`
}
