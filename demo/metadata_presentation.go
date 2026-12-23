package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

type demoMetadataRef struct {
	Key        string `json:"key"`
	MediaType  string `json:"media_type"`
	TMDBID     int    `json:"tmdb_id"`
	InstanceID string `json:"instance_id"`
	RecordID   int    `json:"record_id"`
	EpisodeID  int    `json:"episode_id"`
}

func (ref demoMetadataRef) valid() bool {
	if strings.TrimSpace(ref.Key) == "" || len(ref.Key) > 200 ||
		(ref.MediaType != mediaTypeMovie && ref.MediaType != mediaTypeTV) {
		return false
	}
	if ref.InstanceID == "" {
		return ref.TMDBID > 0 && ref.RecordID == 0 && ref.EpisodeID == 0
	}
	return ref.TMDBID == 0 && ref.RecordID > 0 && ref.EpisodeID >= 0 &&
		(ref.MediaType == mediaTypeTV || ref.EpisodeID == 0)
}

func demoPresentationHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		References []demoMetadataRef `json:"references"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || len(body.References) == 0 || len(body.References) > 50 {
		writeErr(w, http.StatusBadRequest, "provide between 1 and 50 exact metadata references")
		return
	}
	seen := map[string]bool{}
	for _, ref := range body.References {
		if !ref.valid() || seen[ref.Key] {
			writeErr(w, http.StatusBadRequest, "invalid or duplicate metadata reference")
			return
		}
		seen[ref.Key] = true
	}
	reqRoutingMu.Lock()
	defer reqRoutingMu.Unlock()
	u := userByID(userFrom(r).ID)
	out, unavailable := map[string]map[string]string{}, map[string]string{}
	for _, ref := range body.References {
		id, episode, status := demoPresentationIdentity(u, ref)
		if status != 0 {
			writeJSON(w, status, map[string]string{"code": "metadata_access_unavailable", "error": "metadata access unavailable; refresh and retry"})
			return
		}
		p := demoPresentation(ref.MediaType, id, episode, demoMetadataLanguage(r))
		if p == nil {
			unavailable[ref.Key] = "metadata_or_identity_unavailable"
		} else {
			out[ref.Key] = p
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"presentations": out, "unavailable": unavailable,
		"scope": "Only the supplied exact catalog or library identities were checked. Missing presentation does not mean the title is absent."})
}

func demoPresentationIdentity(u *DemoUser, ref demoMetadataRef) (id int, episode DemoEpisode, status int) {
	if u == nil || (u.Role != roleAdmin && len(grantedInstanceIDs(u, reqService(ref.MediaType))) == 0) {
		return 0, episode, http.StatusForbidden
	}
	id = ref.TMDBID
	if ref.InstanceID != "" {
		inst := instMgmtResolve(ref.InstanceID)
		if inst == nil || inst.ServiceType != reqService(ref.MediaType) || !userCanSeeInstance(u, inst.ID) {
			return 0, episode, http.StatusForbidden
		}
		arrEnsureSeeded()
		arrMu.Lock()
		if ref.MediaType == mediaTypeMovie {
			if movie := arrRMovieInLibraryLocked(inst, ref.RecordID); movie != nil {
				id = movie.TmdbID
			}
		} else if series := arrSSeriesByIDLocked(ref.RecordID); series != nil && series.InstanceID == inst.ID {
			id = series.TmdbID
			if ref.EpisodeID != 0 {
				owner, _, _, ep, ok := arrSFindEpisodeLocked(ref.EpisodeID, inst.ID)
				if !ok || owner.ID != ref.RecordID {
					id = 0
				} else {
					episode = ep
				}
			}
		}
		arrMu.Unlock()
	}
	if id == 0 {
		return 0, episode, http.StatusNotFound
	}
	if !cpAllowsTmdb(u, ref.MediaType, id) {
		return 0, episode, http.StatusNotFound
	}
	return id, episode, 0
}

func demoMetadataLanguage(r *http.Request) string {
	tag := r.URL.Query().Get("metadata_language")
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	return base
}

func demoPresentation(kind string, id int, episode DemoEpisode, language string) map[string]string {
	var title, overview, poster, backdrop string
	switch kind {
	case mediaTypeMovie:
		if m, ok := findMovie(id); ok {
			title, overview, poster, backdrop = m.Title, m.Overview, m.PosterPath, m.BackdropPath
		}
	case mediaTypeTV:
		if s, ok := findShow(id); ok {
			title, overview, poster, backdrop = s.Name, s.Overview, s.PosterPath, s.BackdropPath
		}
	}
	if title == "" {
		return nil
	}
	out := map[string]string{"title": title, "source_title": title, "overview": overview, "poster_path": poster, "backdrop_path": backdrop}
	if episode.ID != 0 {
		out["episode_title"], out["overview"] = episode.Name, episode.Overview
	}
	if language == "fr" {
		switch id {
		case demoPlayableMovie:
			out["title"] = "La Dame du vendredi"
			out["overview"] = "Un rédacteur en chef tente de retenir sa meilleure journaliste, qui est aussi son ex-femme."
		case demoPlayableShow:
			out["title"] = "Contes du domaine public"
			if episode.ID == id*1000+101 {
				out["episode_title"] = "Le premier conte"
				out["overview"] = "La troupe ouvre la saison avec un conte classique."
			} else if episode.ID == 0 {
				out["overview"] = "Une anthologie qui réinvente les contes et les mythes du domaine public."
			}
		}
	}
	return out
}

// Discover uses the same authorized fixture presentation as the batch route.
// The app obtains card availability from the per-title status route.
func demoOverlayCatalog(row map[string]any, kind string, r *http.Request) {
	id, _ := row["id"].(int)
	p := demoPresentation(kind, id, DemoEpisode{}, demoMetadataLanguage(r))
	if p == nil {
		return
	}
	field := "title"
	if kind == mediaTypeTV {
		field = "name"
	}
	row["source_"+field], row[field], row["overview"] = p["source_title"], p["title"], p["overview"]
}

func demoWriteCatalog(w http.ResponseWriter, r *http.Request, payload map[string]any, kind string) {
	for _, key := range []string{"results", "cast", "crew"} {
		if rows, ok := payload[key].([]map[string]any); ok {
			for _, row := range rows {
				typeForRow := kind
				if value, ok := row["media_type"].(string); ok {
					typeForRow = value
				}
				demoOverlayCatalog(row, typeForRow, r)
			}
		}
	}
	writeJSON(w, http.StatusOK, payload)
}
