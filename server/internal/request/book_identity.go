package request

import (
	"database/sql"
	"sort"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
)

// bookIdentityWhere follows explicitly verified native delivery bindings only
// within the chosen library. Conflicting bindings are not transitive aliases.
func (s *Service) bookIdentityWhere(db identityReader, instanceID, foreignID string) (string, []any, error) {
	group, ambiguous := s.projectedBookBindings(instanceID, foreignID)
	return bookIdentityWhereWithBindings(db, instanceID, foreignID, group, ambiguous)
}

func bookIdentityWhereWithBindings(db identityReader, instanceID, foreignID string, group map[string]string, ambiguous bool) (string, []any, error) {
	rows, err := db.Query(`SELECT DISTINCT r.foreign_id,d.canonical_foreign_id
 FROM request_log r JOIN request_dispatch d ON d.request_id=r.id
 WHERE r.media_type='book' AND r.instance_id=? AND COALESCE(r.foreign_id,'')!=''
 AND d.canonical_foreign_id!='' AND NOT EXISTS(SELECT 1 FROM book_request_identity_bindings b WHERE b.instance_id=r.instance_id AND b.foreign_id=r.foreign_id) AND NOT EXISTS(SELECT 1 FROM request_narrations n WHERE n.request_id=r.id)
 UNION SELECT foreign_id,canonical_foreign_id FROM book_request_identity_bindings WHERE instance_id=?`, instanceID, instanceID)
	if err != nil {
		return "", nil, err
	}
	links := map[string]map[string]bool{}
	add := func(a, b string) {
		if b == "" {
			return
		}
		if current, ok := group[a]; ok && current != b {
			return
		}
		if links[a] == nil {
			links[a] = map[string]bool{}
		}
		links[a][b] = true
	}
	for rows.Next() {
		var a, b string
		if err = rows.Scan(&a, &b); err != nil {
			rows.Close()
			return "", nil, err
		}
		add(a, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", nil, err
	}
	// The current cached provider identity index can corroborate explicit aliases
	// without adding network latency to durable intake. Never bind by title.
	if ambiguous {
		return "r.foreign_id=?", []any{foreignID}, nil
	} else {
		for alias, canonical := range group {
			if canonical != "" {
				add(alias, canonical)
			}
		}
	}
	canonical := foreignID
	if choices := links[foreignID]; len(choices) > 1 {
		return "", nil, chaptarr.ErrBookIdentityAmbiguous
	} else if len(choices) == 1 {
		for x := range choices {
			canonical = x
		}
	}
	aliases := map[string]bool{foreignID: true, canonical: true}
	// A canonical also mapping to another distinct group is not safe to merge.
	if choices := links[canonical]; len(choices) > 1 || (len(choices) == 1 && !choices[canonical]) {
		return "", nil, chaptarr.ErrBookIdentityAmbiguous
	}
	for alias, choices := range links {
		if len(choices) == 1 && choices[canonical] {
			aliases[alias] = true
		}
	}
	ids := make([]string, 0, len(aliases))
	for id := range aliases {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	return "r.foreign_id IN (" + placeholders + ")", args, nil
}

// The projection contains explicit provider links only; persist its exact
// unambiguous group with admitted intent, never by name or fuzzy lookup.
func (s *Service) projectedBookBindings(instanceID, foreignID string) (map[string]string, bool) {
	group := map[string]string{}
	projection, ok := s.cachedBookProjection("book-live:" + instanceID)
	if !ok {
		return group, false
	}
	canonical, err := projection.Identities.Resolve(foreignID, nil)
	if err != nil {
		return group, err == chaptarr.ErrBookIdentityAmbiguous
	}
	if canonical != "" && !projection.Unresolved[canonical] {
		group[foreignID] = canonical
	}
	for key := range projection.Identities {
		var candidate string
		switch {
		case strings.HasPrefix(key, "hc-book:"):
			candidate = "hc:" + strings.TrimPrefix(key, "hc-book:")
		case strings.HasPrefix(key, "gr-work:"):
			candidate = "gr:" + strings.TrimPrefix(key, "gr-work:")
		case strings.HasPrefix(key, "ol-work:"):
			candidate = "ol:" + strings.TrimPrefix(key, "ol-work:")
		default:
			continue
		}
		if bound, e := projection.Identities.Resolve(candidate, nil); e == nil && bound != "" && !projection.Unresolved[bound] {
			group[candidate] = bound
		} else if e == chaptarr.ErrBookIdentityAmbiguous || (bound != "" && projection.Unresolved[bound]) {
			group[candidate] = ""
		}
	}
	return group, false
}
func persistBookBindings(tx *sql.Tx, instanceID, foreignID string, group map[string]string) error {
	rows, err := tx.Query(`SELECT DISTINCT foreign_id FROM book_request_identity_bindings WHERE instance_id=?`, instanceID)
	if err != nil {
		return err
	}
	prior := map[string]bool{}
	for rows.Next() {
		var alias string
		if err = rows.Scan(&alias); err != nil {
			rows.Close()
			return err
		}
		prior[alias] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for alias, canonical := range group {
		if !prior[alias] && (canonical == "" || canonical != group[foreignID]) {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM book_request_identity_bindings WHERE instance_id=? AND foreign_id=? AND canonical_foreign_id!=?`, instanceID, alias, canonical); err != nil {
			return err
		}
		// An empty binding is a durable cut for an ambiguous alias. It must
		// not resurrect a stale dispatch link after the projection expires.
		if _, err := tx.Exec(`INSERT INTO book_request_identity_bindings(instance_id,foreign_id,canonical_foreign_id) VALUES(?,?,?) ON CONFLICT DO NOTHING`, instanceID, alias, canonical); err != nil {
			return err
		}
	}
	return nil
}
