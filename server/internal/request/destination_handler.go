package request

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
)

// DecodeDestinationBody preserves the existing JSON contract for unrelated
// fields while distinguishing omitted destination input from invalid input.
// MCP and Seerr use it too, so intermediaries cannot silently drop a choice.
func DecodeDestinationBody(reader io.Reader, target any, allowSelection bool, optional bool) error {
	return decodeDestinationBody(reader, target, allowSelection, optional, false, false)
}

// DecodeMediaRequestBody also accepts the native-title precondition used at
// intake. It is not a valid override for approval or delivery actions.
func DecodeMediaRequestBody(reader io.Reader, target any) error {
	return decodeDestinationBody(reader, target, true, false, false, true)
}

func decodeDestinationBody(reader io.Reader, target any, allowSelection, optional, settings, intake bool) error {
	var raw json.RawMessage
	dec := json.NewDecoder(reader)
	if err := dec.Decode(&raw); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		if err != nil {
			return err
		}
		return errInvalidDestination
	}
	fields := json.NewDecoder(bytes.NewReader(raw))
	if first, err := fields.Token(); err != nil || first != json.Delim('{') {
		return errInvalidDestination
	}
	seen := map[string]bool{}
	for fields.More() {
		token, err := fields.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok {
			return errInvalidDestination
		}
		var value json.RawMessage
		if err := fields.Decode(&value); err != nil {
			return err
		}
		switch strings.ToLower(name) {
		case "existing_title_revision":
			var revision string
			if !intake || name != "existing_title_revision" || seen[name] ||
				json.Unmarshal(value, &revision) != nil || !validDestinationToken(revision) {
				return errInvalidDestination
			}
			seen[name] = true
		case "destination_key", "destination_revision":
			var key string
			if !allowSelection || name != strings.ToLower(name) || seen[name] || json.Unmarshal(value, &key) != nil || !validDestinationToken(key) {
				return errInvalidDestination
			}
			seen[name] = true
		case "destination_scope", "allow_choice", "allowed_destination_keys", "default_destination_key", "policy_revision":
			if !settings || name != strings.ToLower(name) || seen[name] {
				return errInvalidDestination
			}
			seen[name] = true
		case "rootfolderpath", "root_folder_path", "rootfolder", "root_folder", "rootfolderid", "root_folder_id", "path", "destination_path", "destination", "destinationkey", "destinationrevision", "destination_id", "destinationid", "destinationpath", "existingtitlerevision":
			return errInvalidDestination
		}
	}
	return json.Unmarshal(raw, target)
}

type destinationEditor struct {
	DestinationOptions
	Scope   string                  `json:"destination_scope,omitempty"`
	Saved   []destinationEditorRoot `json:"saved_destinations,omitempty"`
	Default *destinationEditorRoot  `json:"configured_default,omitempty"`
}

type destinationEditorRoot struct {
	DestinationOption
	Available bool `json:"available"`
}

func destinationAdmin(q requestquota.Queryer, actorID int64) error {
	role, err := requestquota.Role(q, actorID)
	if err != nil {
		return err
	}
	if role != "admin" {
		return ErrTVMatchAdmin
	}
	return nil
}

func (h *Handler) DestinationSettings(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	var userID int64
	if raw := chi.URLParam(r, "userID"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			writeDestinationError(w, errInvalidDestination)
			return
		}
		userID = id
	}
	service, instanceID := chi.URLParam(r, "service"), chi.URLParam(r, "instanceID")
	if (service != movieDestinationService && service != tvDestinationService) || instanceID == "" {
		writeDestinationError(w, errInvalidDestination)
		return
	}
	if err := h.destinationSettings(w, r, claims.UserID, userID, instanceID, service); err != nil && !writeDestinationError(w, err) {
		writeJSON(w, requestErrorStatus(err), map[string]string{"error": "Could not read or save destination settings for this library."})
	}
}

func (h *Handler) destinationSettings(w http.ResponseWriter, r *http.Request, actorID, userID int64, instanceID, service string) error {
	s := h.service
	check := func(q requestquota.Queryer) error {
		if err := destinationAdmin(q, actorID); err != nil {
			return err
		}
		if userID != 0 {
			return checkDestinationAssignment(q, userID, instanceID, service)
		}
		return nil
	}
	if err := check(s.db); err != nil {
		return err
	}
	cfg, err := readDestinationConfig(s.db, userID, instanceID, service)
	if err != nil {
		return err
	}
	roots, err := s.destinationRoots(cfg)
	if err != nil {
		return err
	}
	revision := destinationDigest("editor", userID, cfg, roots)
	if r.Method == http.MethodGet {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err := check(tx); err != nil {
			return err
		}
		if err := cfg.check(tx, userID); err != nil {
			return err
		}
		out := destinationEditor{DestinationOptions: DestinationOptions{
			Supported: true, Applicable: true, InstanceID: instanceID, Revision: revision, Choices: cfg.options(roots, true), Choose: cfg.Policy.Choose,
		}}
		if root, err := cfg.automatic(roots); err == nil {
			out.DefaultKey = cfg.key(root)
		} else {
			out.Blocker = err.Error()
		}
		if userID != 0 {
			out.Scope = cfg.Policy.Scope
			for _, root := range cfg.Policy.Allowed {
				out.Saved = append(out.Saved, destinationEditorRoot{
					DestinationOption: cfg.options([]destinationRoot{root}, true)[0],
					Available:         cfg.Policy.Generation == cfg.Generation && slices.Contains(roots, root),
				})
			}
		}
		if cfg.Default != nil {
			out.Default = &destinationEditorRoot{
				DestinationOption: cfg.options([]destinationRoot{*cfg.Default}, true)[0],
				Available:         cfg.DefaultGeneration == cfg.Generation && slices.Contains(roots, *cfg.Default),
			}
		}
		writeJSON(w, 200, out)
		return nil
	}
	var input struct {
		Revision string          `json:"policy_revision"`
		Default  json.RawMessage `json:"default_destination_key"`
		Scope    string          `json:"destination_scope"`
		Choose   *bool           `json:"allow_choice"`
		Allowed  json.RawMessage `json:"allowed_destination_keys"`
	}
	if err := decodeDestinationBody(http.MaxBytesReader(w, r.Body, 64<<10), &input, false, false, true, false); err != nil || !validDestinationToken(input.Revision) {
		return errInvalidDestination
	}
	if input.Revision != revision {
		return errDestinationChanged
	}
	tx, err := requestquota.Begin(s.db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := check(tx); err != nil {
		return err
	}
	if err := cfg.check(tx, userID); err != nil {
		return err
	}
	if userID == 0 {
		if len(input.Default) == 0 || input.Scope != "" || input.Choose != nil || input.Allowed != nil {
			return errInvalidDestination
		}
		if bytes.Equal(input.Default, []byte("null")) {
			_, err = tx.Exec(`DELETE FROM instance_request_destinations WHERE instance_id=?`, instanceID)
		} else {
			var key string
			if json.Unmarshal(input.Default, &key) != nil || !validDestinationToken(key) {
				return errInvalidDestination
			}
			root, err := destinationCandidate(cfg, roots, key)
			if err != nil {
				return err
			}
			raw, _ := json.Marshal(root)
			if _, err := tx.Exec(`INSERT INTO instance_request_destinations(instance_id,generation,root) VALUES (?,?,?)
				ON CONFLICT(instance_id) DO UPDATE SET generation=excluded.generation,root=excluded.root`, instanceID, cfg.Generation, string(raw)); err != nil {
				return err
			}
		}
	} else {
		if input.Choose == nil || input.Default != nil {
			return errInvalidDestination
		}
		err = saveDestinationPolicy(tx, cfg, userID, input.Scope, *input.Choose, input.Allowed, roots)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func saveDestinationPolicy(tx *sql.Tx, cfg destinationConfig, userID int64, scope string, choose bool, input json.RawMessage, roots []destinationRoot) error {
	allowed := []destinationRoot{}
	generation := cfg.Generation
	switch scope {
	case destinationAll, destinationDefaultOnly:
		if input != nil || (scope == destinationDefaultOnly && choose) {
			return errInvalidDestination
		}
	case destinationRestricted:
		if input == nil && cfg.Policy.Scope == destinationRestricted {
			// A picker-only edit must retain even the stale saved identities,
			// with their original connection generation.
			allowed, generation = cfg.Policy.Allowed, cfg.Policy.Generation
			break
		}
		var keys []string
		if json.Unmarshal(input, &keys) != nil || len(keys) == 0 {
			return errInvalidDestination
		}
		for _, key := range keys {
			if !validDestinationToken(key) {
				return errInvalidDestination
			}
			root, err := destinationCandidate(cfg, roots, key)
			if err != nil {
				return err
			}
			allowed = append(allowed, root)
		}
		slices.SortFunc(allowed, func(a, b destinationRoot) int {
			return strings.Compare(a.Path, b.Path)
		})
		allowed = slices.Compact(allowed)
	default:
		return errInvalidDestination
	}
	raw, _ := json.Marshal(allowed)
	_, err := tx.Exec(`INSERT INTO user_request_destinations(user_id,instance_id,generation,destination_scope,allow_choice,allowed_roots,revision)
		VALUES (?,?,?,?,?,?,1) ON CONFLICT(user_id,instance_id) DO UPDATE SET generation=excluded.generation,
		destination_scope=excluded.destination_scope, allow_choice=excluded.allow_choice, allowed_roots=excluded.allowed_roots,
		revision=user_request_destinations.revision+1`, userID, cfg.InstanceID, generation, scope, choose, string(raw))
	return err
}

func (h *Handler) ReviewDestinations(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id < 1 {
		writeDestinationError(w, errInvalidDestination)
		return
	}
	view, err := h.service.pendingDestinations(claims.UserID, id)
	if err != nil {
		if !writeDestinationError(w, err) {
			writeJSON(w, requestErrorStatus(err), map[string]string{"error": err.Error()})
		}
		return
	}
	writeJSON(w, 200, view)
}

func (s *Service) pendingDestinations(actorID, id int64) (*DestinationOptions, error) {
	if err := destinationAdmin(s.db, actorID); err != nil {
		return nil, err
	}
	r, status, err := s.loadRequest(id)
	if err != nil {
		return nil, err
	}
	service := destinationService(r.mediaType)
	if service == "" || status != StatusPending || r.parkReason != "" {
		return nil, errDestinationChanged
	}
	authority, err := requestAuthority(s.db, r.userID)
	if err != nil {
		return nil, err
	}
	if err := s.checkContentPolicy(r.userID, s.userIsAdmin(r.userID), r.mediaType, r.tmdbID); err != nil {
		return nil, err
	}
	review, err := s.reviewPendingDestination(id, r)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := destinationAdmin(tx, actorID); err != nil {
		return nil, err
	}
	if err := checkDestinationAuthority(tx, r, authority, service); err != nil {
		return nil, err
	}
	if err := review.check(tx, id, r.userID); err != nil {
		return nil, err
	}
	if err := checkPendingDestinationDecision(tx, id, r); err != nil {
		return nil, err
	}
	return &review.view, nil
}

func (s *Service) reviewPendingDestination(id int64, r *resolvedRequest) (*destinationReview, error) {
	if r.mediaType == "movie" {
		return s.reviewMovieDestination(id, r)
	}
	target, _, _, err := s.loadTVTarget(id)
	if errors.Is(err, sql.ErrNoRows) {
		// Review is read-only, even for rows predating durable TV targets.
		target, err = s.prepareTVTarget(r)
	}
	if err != nil {
		return nil, err
	}
	return s.reviewTVDestination(id, r, target)
}

func checkPendingDestinationDecision(q requestquota.Queryer, id int64, r *resolvedRequest) error {
	var pending bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM request_log WHERE id=? AND user_id=? AND instance_id=?
		AND status='pending' AND park_reason IS NULL)`, id, r.userID, r.instanceID).Scan(&pending); err != nil {
		return err
	}
	if !pending {
		return errDestinationChanged
	}
	return nil
}
