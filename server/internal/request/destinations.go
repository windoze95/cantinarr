package request

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/requestquota"
)

type destinationError struct {
	status int
	code   string
	text   string
}

func (e *destinationError) Error() string { return e.text }

var (
	errInvalidDestination    = &destinationError{400, "invalid_destination", "Invalid destination selection."}
	errDestinationChoice     = &destinationError{403, "destination_choice_forbidden", "You cannot choose a destination for this library."}
	errDestinationChanged    = &destinationError{409, "destination_changed", "The library or destination choices changed. Refresh and review the request again."}
	errDestinationMissing    = &destinationError{409, "destination_unavailable", "The saved destination is unavailable or no longer allowed. Review the destinations before continuing."}
	errDestinationExisting   = &destinationError{409, "destination_not_applicable", "This title already has a library location. A destination applies only to a new title."}
	errDestinationUnreadable = &destinationError{503, "destinations_unreadable", "Could not verify the destination or title in this library. Try again."}
)

func writeDestinationError(w http.ResponseWriter, err error) bool {
	var failure *destinationError
	if !errors.As(err, &failure) {
		return false
	}
	writeJSON(w, failure.status, map[string]string{"code": failure.code, "error": failure.text})
	return true
}

// DestinationErrorStatus allows compatibility routes to keep their own
// response envelope while preserving destination conflict semantics.
func DestinationErrorStatus(err error) (int, bool) {
	var failure *destinationError
	if errors.As(err, &failure) {
		return failure.status, true
	}
	return 0, false
}

const (
	destinationDefaultOnly = "default_only"
	destinationAll         = "all"
	destinationRestricted  = "restricted"
)

func destinationService(mediaType string) string {
	switch mediaType {
	case "movie":
		return movieDestinationService
	case "tv":
		return tvDestinationService
	default:
		return ""
	}
}

type destinationRoot struct {
	ID   int    `json:"id"`
	Path string `json:"path"`
}

func (r destinationRoot) valid() bool {
	return r.ID > 0 && strings.TrimSpace(r.Path) != "" && !strings.ContainsRune(r.Path, 0)
}

func validDestinationCatalog(roots []destinationRoot) bool {
	ids, paths := map[int]bool{}, map[string]bool{}
	for _, root := range roots {
		if !root.valid() || ids[root.ID] || paths[root.Path] {
			return false
		}
		ids[root.ID], paths[root.Path] = true, true
	}
	return true
}

type destinationPolicy struct {
	Scope      string
	Choose     bool
	Generation int64
	Revision   int64
	Allowed    []destinationRoot
}

type destinationConfig struct {
	InstanceID        string
	Service           string
	Generation        int64
	DefaultGeneration int64
	Default           *destinationRoot
	Policy            destinationPolicy
}

// Scopes have distinct storage representations. Bad saved data cannot be
// interpreted as an unconfigured user or an unrestricted policy.
func readDestinationConfig(q requestquota.Queryer, userID int64, instanceID, service string) (destinationConfig, error) {
	cfg := destinationConfig{InstanceID: instanceID, Service: service}
	var rawDefault sql.NullString
	var allowed string
	err := q.QueryRow(`SELECT i.destination_generation, COALESCE(d.generation,0), d.root,
		COALESCE(p.destination_scope,'default_only'), COALESCE(p.allow_choice,0),
		COALESCE(p.generation,i.destination_generation), COALESCE(p.revision,0), COALESCE(p.allowed_roots,'[]')
		FROM service_instances i LEFT JOIN instance_request_destinations d ON d.instance_id=i.id
		LEFT JOIN user_request_destinations p ON p.instance_id=i.id AND p.user_id=?
		WHERE i.id=? AND i.service_type=?`, userID, instanceID, service).Scan(
		&cfg.Generation, &cfg.DefaultGeneration, &rawDefault, &cfg.Policy.Scope, &cfg.Policy.Choose,
		&cfg.Policy.Generation, &cfg.Policy.Revision, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, ErrArrInstanceInvalid
	}
	if err != nil {
		return cfg, err
	}
	if rawDefault.Valid {
		cfg.Default = &destinationRoot{}
		if json.Unmarshal([]byte(rawDefault.String), cfg.Default) != nil || !cfg.Default.valid() {
			return cfg, errDestinationMissing
		}
	}
	policy := &cfg.Policy
	if json.Unmarshal([]byte(allowed), &policy.Allowed) != nil || policy.Allowed == nil || !validDestinationCatalog(policy.Allowed) {
		return cfg, errDestinationMissing
	}
	switch policy.Scope {
	case destinationRestricted:
		if len(policy.Allowed) == 0 {
			return cfg, errDestinationMissing
		}
	case destinationAll, destinationDefaultOnly:
		if len(policy.Allowed) != 0 || (policy.Scope == destinationDefaultOnly && policy.Choose) {
			return cfg, errDestinationMissing
		}
	default:
		return cfg, errDestinationMissing
	}
	return cfg, nil
}

func destinationDigest(values ...any) string {
	raw, _ := json.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (c destinationConfig) key(root destinationRoot) string {
	return destinationDigest(c.Service, c.InstanceID, c.Generation, root)
}

func (c destinationConfig) check(q requestquota.Queryer, userID int64) error {
	if c.Policy.Scope == "" {
		return c.checkGeneration(q)
	}
	current, err := readDestinationConfig(q, userID, c.InstanceID, c.Service)
	if err != nil {
		return err
	}
	if destinationDigest(current) != destinationDigest(c) {
		return errDestinationChanged
	}
	return nil
}

func (c destinationConfig) checkGeneration(q requestquota.Queryer) error {
	var generation int64
	err := q.QueryRow(`SELECT destination_generation FROM service_instances WHERE id=? AND service_type=?`,
		c.InstanceID, c.Service).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && generation != c.Generation) {
		return errDestinationChanged
	}
	return err
}

func (c destinationConfig) loadPolicy(q requestquota.Queryer, userID int64) (destinationConfig, error) {
	current, err := readDestinationConfig(q, userID, c.InstanceID, c.Service)
	if err == nil && current.Generation != c.Generation {
		err = errDestinationChanged
	}
	return current, err
}

func checkDestinationAssignment(q requestquota.Queryer, userID int64, instanceID, service string) error {
	var assigned bool
	err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM user_instance_grants g
		JOIN service_instances i ON i.id=g.instance_id WHERE g.user_id=? AND i.id=? AND i.service_type=?)`,
		userID, instanceID, service).Scan(&assigned)
	if err != nil {
		return err
	}
	if !assigned {
		return ErrArrInstanceForbidden
	}
	return nil
}

func (c destinationConfig) eligible(roots []destinationRoot) []destinationRoot {
	if c.Policy.Generation != c.Generation {
		return nil
	}
	if c.Policy.Scope != destinationRestricted {
		return roots
	}
	allowed := make([]destinationRoot, 0, len(c.Policy.Allowed))
	for _, root := range roots {
		if slices.Contains(c.Policy.Allowed, root) {
			allowed = append(allowed, root)
		}
	}
	return allowed
}

func (c destinationConfig) automatic(roots []destinationRoot) (destinationRoot, error) {
	allowed := c.eligible(roots)
	if c.Default != nil {
		if c.DefaultGeneration != c.Generation || !slices.Contains(roots, *c.Default) {
			return destinationRoot{}, errDestinationMissing
		}
		if slices.Contains(allowed, *c.Default) {
			return *c.Default, nil
		}
	}
	if len(allowed) == 0 {
		return destinationRoot{}, errDestinationMissing
	}
	if c.Default != nil {
		return slices.MinFunc(allowed, func(a, b destinationRoot) int {
			return strings.Compare(a.Path, b.Path)
		}), nil
	}
	return allowed[0], nil
}

type destinationSelection struct {
	DestinationKey      string `json:"destination_key,omitempty"`
	DestinationRevision string `json:"destination_revision,omitempty"`
}

func (d destinationSelection) supplied() bool {
	return d.DestinationKey != "" || d.DestinationRevision != ""
}

func (d destinationSelection) valid() bool {
	return (d.DestinationKey == "" || validDestinationToken(d.DestinationKey)) &&
		(!d.supplied() || validDestinationToken(d.DestinationRevision))
}

func validDestinationToken(key string) bool {
	return len(key) == 64 && strings.Trim(key, "0123456789abcdef") == ""
}

type savedDestination struct {
	InstanceID string          `json:"instance_id"`
	Generation int64           `json:"generation"`
	NativeID   int             `json:"native_id,omitempty"`
	Original   destinationRoot `json:"original,omitzero"`
	Effective  destinationRoot `json:"effective,omitzero"`
	Source     string          `json:"source,omitempty"`
	Scope      string          `json:"scope,omitempty"`
	Override   bool            `json:"override,omitempty"`
}

func loadDestination(q requestquota.Queryer, id int64) (*savedDestination, error) {
	var raw sql.NullString
	var pinned bool
	err := q.QueryRow(`SELECT r.destination_pinned,d.snapshot FROM request_log r
		LEFT JOIN request_destinations d ON d.request_id=r.id WHERE r.id=?`, id).Scan(&pinned, &raw)
	if err != nil {
		return nil, err
	}
	if !raw.Valid {
		if pinned {
			return nil, errDestinationMissing
		}
		return nil, nil
	}
	var saved savedDestination
	if json.Unmarshal([]byte(raw.String), &saved) != nil || saved.InstanceID == "" || saved.Generation < 0 || saved.NativeID < 0 {
		return nil, errDestinationMissing
	}
	if saved.NativeID > 0 {
		if saved.Original != (destinationRoot{}) || saved.Effective != (destinationRoot{}) || saved.Source != "" || saved.Scope != "" || saved.Override {
			return nil, errDestinationMissing
		}
		return &saved, nil
	}
	if !saved.Original.valid() || !saved.Effective.valid() || (!saved.Override && saved.Original != saved.Effective) ||
		(saved.Source != "automatic" && saved.Source != "requester" && saved.Source != "legacy") ||
		(saved.Scope != destinationDefaultOnly && saved.Scope != destinationAll && saved.Scope != destinationRestricted) {
		return nil, errDestinationMissing
	}
	return &saved, nil
}

func storeDestination(tx *sql.Tx, id int64, saved *savedDestination) error {
	if saved == nil {
		return nil
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO request_destinations(request_id,snapshot) VALUES (?,?)
		ON CONFLICT(request_id) DO UPDATE SET snapshot=excluded.snapshot`, id, string(raw))
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE request_log SET destination_pinned=1 WHERE id=?`, id)
	return err
}

func checkSavedDestination(q requestquota.Queryer, id int64, expected *savedDestination) error {
	current, err := loadDestination(q, id)
	if err != nil {
		return err
	}
	if (current == nil) != (expected == nil) || (current != nil && *current != *expected) {
		return errDestinationChanged
	}
	return nil
}

func checkDestinationDeliveryLease(q requestquota.Queryer, id int64, token string) error {
	var held bool
	now := time.Now().Unix()
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_dispatch d JOIN request_log r ON r.id=d.request_id
		JOIN request_dispatch_locks l ON l.instance_id=r.instance_id
		WHERE d.request_id=? AND r.status='pending' AND r.park_reason='delivery' AND d.format=''
		AND d.state='processing' AND d.lease_token=? AND l.lease_token=? AND d.lease_until>? AND l.lease_until>?)`,
		id, token, token, now, now).Scan(&held); err != nil {
		return err
	}
	if !held {
		return errDestinationChanged
	}
	return nil
}

func (c destinationConfig) checkRoot(saved savedDestination, roots []destinationRoot) error {
	if saved.InstanceID != c.InstanceID || saved.Generation != c.Generation {
		return errDestinationChanged
	}
	if saved.Scope != destinationDefaultOnly && c.Policy.Revision == 0 {
		return errDestinationMissing
	}
	if !slices.Contains(c.eligible(roots), saved.Effective) {
		return errDestinationMissing
	}
	if !saved.Override && saved.Source == "requester" && !c.Policy.Choose {
		return errDestinationChoice
	}
	if c.Policy.Scope == destinationDefaultOnly && (saved.Scope != destinationDefaultOnly || saved.Override) {
		current, err := c.automatic(roots)
		if err != nil || current != saved.Effective {
			return errDestinationMissing
		}
	}
	return nil
}

type DestinationOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Path  string `json:"path,omitempty"`
}

type DestinationSummary struct {
	Label     string `json:"label"`
	Path      string `json:"path"`
	Available *bool  `json:"available,omitempty"`
}

type DestinationOptions struct {
	ExistingTitleRevision string              `json:"existing_title_revision,omitempty"`
	Supported             bool                `json:"request_destinations"`
	Applicable            bool                `json:"destination_applicable"`
	Choose                bool                `json:"can_choose_destination"`
	Revision              string              `json:"destination_revision,omitempty"`
	DefaultKey            string              `json:"default_destination_key,omitempty"`
	Choices               []DestinationOption `json:"destinations"`
	Original              *DestinationSummary `json:"original_destination,omitempty"`
	Effective             *DestinationSummary `json:"effective_destination,omitempty"`
	Blocker               string              `json:"destination_blocker,omitempty"`
	InstanceID            string              `json:"destination_instance_id"`
}

func (c destinationConfig) existingTitleRevision(r *resolvedRequest, nativeID int, match string) string {
	return destinationDigest("existing-title", r.userID, r.tmdbID, c.Service, c.InstanceID, c.Generation, nativeID, match)
}

func (c destinationConfig) checkExistingTitle(r *resolvedRequest, nativeID int, match string) error {
	if r.existingTitleRevision != "" &&
		(nativeID <= 0 || r.existingTitleRevision != c.existingTitleRevision(r, nativeID, match)) {
		return errDestinationChanged
	}
	return nil
}

func destinationLabel(path string) string {
	label := strings.TrimRight(path, `/\`)
	if end := strings.LastIndexAny(label, `/\`); end >= 0 {
		label = label[end+1:]
	}
	if label == "" {
		return "Root folder"
	}
	return label
}

func (c destinationConfig) options(roots []destinationRoot, paths bool) []DestinationOption {
	counts := map[string]int{}
	for _, root := range roots {
		counts[destinationLabel(root.Path)]++
	}
	options := make([]DestinationOption, 0, len(roots))
	for _, root := range roots {
		label := destinationLabel(root.Path)
		if counts[label] > 1 {
			label = fmt.Sprintf("%s (#%d)", label, root.ID)
		}
		option := DestinationOption{Key: c.key(root), Label: label}
		if paths {
			option.Path = root.Path
		}
		options = append(options, option)
	}
	return options
}

func destinationSummaries(saved *savedDestination) (*DestinationSummary, *DestinationSummary) {
	if saved == nil || saved.NativeID != 0 {
		return nil, nil
	}
	return &DestinationSummary{Label: destinationLabel(saved.Original.Path), Path: saved.Original.Path},
		&DestinationSummary{Label: destinationLabel(saved.Effective.Path), Path: saved.Effective.Path}
}

func destinationCandidate(c destinationConfig, roots []destinationRoot, key string) (destinationRoot, error) {
	for _, root := range roots {
		if c.key(root) == key {
			return root, nil
		}
	}
	return destinationRoot{}, errDestinationMissing
}
