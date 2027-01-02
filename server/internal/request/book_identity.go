package request

import (
	"sort"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
)

// bookIdentityWhere follows explicitly verified native delivery bindings only
// within the chosen library. Conflicting bindings are not transitive aliases.
func (s *Service) bookIdentityWhere(db identityReader, instanceID, foreignID string) (string, []any, error) {
	rows, err := db.Query(`SELECT DISTINCT r.foreign_id,d.canonical_foreign_id
 FROM request_log r JOIN request_dispatch d ON d.request_id=r.id
 WHERE r.media_type='book' AND r.instance_id=? AND COALESCE(r.foreign_id,'')!=''
 AND d.canonical_foreign_id!='' AND NOT EXISTS(SELECT 1 FROM request_narrations n WHERE n.request_id=r.id)`, instanceID)
	if err != nil {
		return "", nil, err
	}
	links := map[string]map[string]bool{}
	add := func(a, b string) {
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
	if projection, ok := s.cachedBookProjection("book-live:" + instanceID); ok {
		if canonical, e := projection.Identities.Resolve(foreignID, nil); e == nil && canonical != "" {
			add(foreignID, canonical)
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
				if bound, e := projection.Identities.Resolve(candidate, nil); e == nil && bound == canonical {
					add(candidate, bound)
				}
			}
		} else if e == chaptarr.ErrBookIdentityAmbiguous {
			// Preserve durable intent, but do not merge an unresolved match.
			// The existing worker will surface attention rather than mutate.
			return "r.foreign_id=?", []any{foreignID}, nil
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
