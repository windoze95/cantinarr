package mcp

import (
	"crypto/sha256"
	"fmt"
	"sort"
	"strings"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/lidarr"
	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

const releaseReferencePrefix = "[REDACTED release sha256:"

// releaseGUIDReference turns an arr release GUID into a stable, one-way
// selector. Release GUIDs are download capabilities: some are obvious signed
// URLs, while others are opaque tokens, so none of them are safe model data.
func releaseGUIDReference(guid string) string {
	digest := sha256.Sum256([]byte(guid))
	return fmt.Sprintf("%s%x]", releaseReferencePrefix, digest[:8])
}

func isReleaseGUIDReference(reference string) bool {
	const digestHexLen = 16
	if len(reference) != len(releaseReferencePrefix)+digestHexLen+1 ||
		!strings.HasPrefix(reference, releaseReferencePrefix) || reference[len(reference)-1] != ']' {
		return false
	}
	for _, char := range reference[len(releaseReferencePrefix) : len(reference)-1] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

// canonicalReleaseGUIDReference is a defense-in-depth ToolResult boundary.
// Search rendering hashes raw GUIDs directly; this helper also catches a raw
// reference if another producer constructs ReleaseCandidates in the future.
func canonicalReleaseGUIDReference(reference string) string {
	if isReleaseGUIDReference(reference) {
		return reference
	}
	return releaseGUIDReference(reference)
}

// scrubRawReleaseGUIDs prevents a capability repeated in untrusted display
// metadata (for example, an indexer title or rejection string) from bypassing
// the dedicated GUID field's one-way rendering.
func scrubRawReleaseGUIDs(value string, releases []releaseCapability) string {
	capabilities := make([]string, 0, len(releases))
	seen := make(map[string]struct{}, len(releases))
	for _, release := range releases {
		if release.guid == "" {
			continue
		}
		if _, ok := seen[release.guid]; ok {
			continue
		}
		seen[release.guid] = struct{}{}
		capabilities = append(capabilities, release.guid)
	}
	sort.SliceStable(capabilities, func(i, j int) bool { return len(capabilities[i]) > len(capabilities[j]) })
	for _, capability := range capabilities {
		value = strings.ReplaceAll(value, capability, releaseGUIDReference(capability))
	}
	return value
}

type scopedReleaseGrabParams struct {
	GUID          string `json:"guid"`
	IndexerID     int    `json:"indexer_id"`
	MediaType     string `json:"media_type"`
	InstanceID    string `json:"instance_id"`
	TmdbID        int    `json:"tmdb_id"`
	SeasonNumber  *int   `json:"season_number"`
	EpisodeNumber *int   `json:"episode_number"`
	BookID        int    `json:"book_id"`
	AlbumID       int    `json:"album_id"`
}

type releaseCapability struct {
	guid      string
	indexerID int
}

// resolveFreshReleaseGUID matches a model-safe selector against a just-fetched
// exact-scope release list. The raw capability exists only on this stack long
// enough to dispatch it. A 64-bit selector collision or duplicate is treated
// as ambiguity and never guessed through.
func resolveFreshReleaseGUID(reference string, indexerID int, releases []releaseCapability) (string, error) {
	if !isReleaseGUIDReference(reference) {
		return "", &MutationNotStartedError{Detail: "guid must be the exact one-way release reference returned by search_releases"}
	}
	if indexerID <= 0 {
		return "", &MutationNotStartedError{Detail: "indexer_id must be a positive id returned by search_releases"}
	}

	matches := make([]string, 0, 1)
	for _, release := range releases {
		if release.guid != "" && release.indexerID == indexerID && releaseGUIDReference(release.guid) == reference {
			matches = append(matches, release.guid)
		}
	}
	if len(matches) == 0 {
		return "", &MutationNotStartedError{Detail: "the release reference and indexer_id were not present in a fresh search of the requested scope; search again and review the current candidates"}
	}
	if len(matches) != 1 {
		return "", &MutationNotStartedError{Detail: "the release reference is ambiguous in a fresh search of the requested scope; no release was grabbed"}
	}
	return matches[0], nil
}

func radarrReleaseCapabilities(releases []radarr.Release) []releaseCapability {
	out := make([]releaseCapability, 0, len(releases))
	for _, release := range releases {
		out = append(out, releaseCapability{guid: release.GUID, indexerID: release.IndexerID})
	}
	return out
}

func sonarrReleaseCapabilities(releases []sonarr.Release) []releaseCapability {
	out := make([]releaseCapability, 0, len(releases))
	for _, release := range releases {
		out = append(out, releaseCapability{guid: release.GUID, indexerID: release.IndexerID})
	}
	return out
}

func chaptarrReleaseCapabilities(releases []chaptarr.Release) []releaseCapability {
	out := make([]releaseCapability, 0, len(releases))
	for _, release := range releases {
		out = append(out, releaseCapability{guid: release.GUID, indexerID: release.IndexerID})
	}
	return out
}

func lidarrReleaseCapabilities(releases []lidarr.Release) []releaseCapability {
	out := make([]releaseCapability, 0, len(releases))
	for _, release := range releases {
		out = append(out, releaseCapability{guid: release.GUID, indexerID: release.IndexerID})
	}
	return out
}

// resolveScopedRelease passes the exact live candidate to the action planner.
// The raw GUID is held only by the in-memory dispatch, never by the queue.
func resolveScopedRelease(rc *radarr.Client, sc *sonarr.Client, cc *chaptarr.Client, lc *lidarr.Client, params scopedReleaseGrabParams,
	resolved func(target string, identity any, candidate ReleaseCandidate, guid string) error,
) error {
	if !isReleaseGUIDReference(params.GUID) {
		return &MutationNotStartedError{Detail: "guid must be the exact one-way release reference returned by search_releases"}
	}
	if params.IndexerID <= 0 {
		return &MutationNotStartedError{Detail: "indexer_id must be a positive id returned by search_releases"}
	}

	switch params.MediaType {
	case "movie":
		if params.TmdbID <= 0 || params.SeasonNumber != nil || params.EpisodeNumber != nil || params.BookID != 0 || params.AlbumID != 0 {
			return &MutationNotStartedError{Detail: "movie grab_release requires only a positive tmdb_id as its media scope"}
		}
		if rc == nil {
			return &MutationNotStartedError{Detail: "Radarr is not configured for the selected instance"}
		}
		movies, err := rc.GetMovies()
		if err != nil {
			return fmt.Errorf("resolve scoped movie before release grab: %w", err)
		}
		matchingMovies := make([]radarr.Movie, 0, 1)
		for _, movie := range movies {
			if movie.ID > 0 && movie.TmdbID == params.TmdbID {
				matchingMovies = append(matchingMovies, movie)
			}
		}
		if len(matchingMovies) != 1 {
			return &MutationNotStartedError{Detail: "tmdb_id did not resolve to exactly one matching movie in the selected Radarr instance"}
		}
		releases, err := rc.SearchReleases(matchingMovies[0].ID)
		if err != nil {
			return fmt.Errorf("refresh scoped movie releases before grab: %w", err)
		}
		capabilities := radarrReleaseCapabilities(releases)
		guid, err := resolveFreshReleaseGUID(params.GUID, params.IndexerID, capabilities)
		if err != nil {
			return err
		}
		movie := matchingMovies[0]
		target := libraryReviewTitle(safeReleaseText(movie.Title, capabilities), movie.ID, movie.Year)
		return resolved(target, movie,
			exactReleaseCandidate(releases, capabilities, guid, params.IndexerID, radarrReleaseCandidates), guid)

	case "tv":
		if params.TmdbID <= 0 || params.SeasonNumber == nil || *params.SeasonNumber < 0 || params.BookID != 0 || params.AlbumID != 0 ||
			(params.EpisodeNumber != nil && *params.EpisodeNumber <= 0) {
			return &MutationNotStartedError{Detail: "TV grab_release requires a positive tmdb_id, a non-negative season_number, and optionally a positive episode_number"}
		}
		if sc == nil {
			return &MutationNotStartedError{Detail: "Sonarr is not configured for the selected instance"}
		}
		allSeries, err := sc.GetAllSeries()
		if err != nil {
			return fmt.Errorf("resolve scoped series before release grab: %w", err)
		}
		matchingSeries := make([]sonarr.Series, 0, 1)
		for _, series := range allSeries {
			if series.ID > 0 && series.TmdbID == params.TmdbID {
				matchingSeries = append(matchingSeries, series)
			}
		}
		if len(matchingSeries) != 1 {
			return &MutationNotStartedError{Detail: "tmdb_id did not resolve to exactly one matching series in the selected Sonarr instance"}
		}

		series := matchingSeries[0]
		var episodeID int
		var releases []sonarr.Release
		if params.EpisodeNumber != nil {
			episodes, err := sc.GetEpisodes(matchingSeries[0].ID, *params.SeasonNumber)
			if err != nil {
				return fmt.Errorf("resolve scoped episode before release grab: %w", err)
			}
			matchingEpisodes := make([]sonarr.Episode, 0, 1)
			for _, episode := range episodes {
				if episode.ID > 0 && episode.SeasonNumber == *params.SeasonNumber && episode.EpisodeNumber == *params.EpisodeNumber {
					matchingEpisodes = append(matchingEpisodes, episode)
				}
			}
			if len(matchingEpisodes) != 1 {
				return &MutationNotStartedError{Detail: "season_number and episode_number did not resolve to exactly one matching episode in the selected Sonarr instance"}
			}
			episodeID = matchingEpisodes[0].ID
			releases, err = sc.SearchEpisodeReleases(episodeID)
		} else {
			releases, err = sc.SearchReleases(matchingSeries[0].ID, *params.SeasonNumber)
		}
		if err != nil {
			return fmt.Errorf("refresh scoped TV releases before grab: %w", err)
		}
		capabilities := sonarrReleaseCapabilities(releases)
		guid, err := resolveFreshReleaseGUID(params.GUID, params.IndexerID, capabilities)
		if err != nil {
			return err
		}
		target := libraryReviewTitle(safeReleaseText(series.Title, capabilities), series.ID, series.Year)
		target += fmt.Sprintf(", season %d", *params.SeasonNumber)
		if params.EpisodeNumber != nil {
			target += fmt.Sprintf(", episode %d (episode ID #%d)", *params.EpisodeNumber, episodeID)
		}
		return resolved(target,
			[]any{series.ID, series.TmdbID, series.TvdbID, series.QualityProfileID, episodeID},
			exactReleaseCandidate(releases, capabilities, guid, params.IndexerID, sonarrReleaseCandidates), guid)

	case "book":
		if params.BookID <= 0 || params.AlbumID != 0 || params.TmdbID != 0 || params.SeasonNumber != nil || params.EpisodeNumber != nil {
			return &MutationNotStartedError{Detail: "book grab_release requires only a positive book_id as its media scope"}
		}
		if cc == nil {
			return &MutationNotStartedError{Detail: "Chaptarr is not configured for the selected instance"}
		}
		book, err := cc.GetBook(params.BookID)
		if err != nil || book == nil || book.ID != params.BookID {
			return &MutationNotStartedError{Detail: "Could not verify the book in the selected library."}
		}
		releases, err := cc.SearchReleases(params.BookID)
		if err != nil {
			return fmt.Errorf("refresh scoped book releases before grab: %w", err)
		}
		capabilities := chaptarrReleaseCapabilities(releases)
		guid, err := resolveFreshReleaseGUID(params.GUID, params.IndexerID, capabilities)
		if err != nil {
			return err
		}
		target := libraryReviewTitle(safeReleaseText(book.Title, capabilities), book.ID, mediaReleaseYear(book.ReleaseDate))
		return resolved(target, []any{book.ID, book.ForeignBookID, book.MediaType, book.AuthorID},
			exactReleaseCandidate(releases, capabilities, guid, params.IndexerID, chaptarrReleaseCandidates), guid)

	case "music":
		if params.AlbumID <= 0 || params.TmdbID != 0 || params.BookID != 0 || params.SeasonNumber != nil || params.EpisodeNumber != nil {
			return &MutationNotStartedError{Detail: "music grab_release requires only a positive album_id as its media scope"}
		}
		if lc == nil {
			return &MutationNotStartedError{Detail: "Lidarr is not configured for the selected instance"}
		}
		album, err := lc.GetAlbum(params.AlbumID)
		if err != nil || album == nil || album.ID != params.AlbumID {
			return &MutationNotStartedError{Detail: "Could not verify the album in the selected library."}
		}
		releases, err := lc.SearchReleases(params.AlbumID)
		if err != nil {
			return fmt.Errorf("refresh scoped album releases before grab: %w", err)
		}
		capabilities := lidarrReleaseCapabilities(releases)
		guid, err := resolveFreshReleaseGUID(params.GUID, params.IndexerID, capabilities)
		if err != nil {
			return err
		}
		target := libraryReviewTitle(safeReleaseText(album.Title, capabilities), album.ID, mediaReleaseYear(album.ReleaseDate))
		return resolved(target, []any{album.ID, album.ForeignAlbumID, album.ArtistID},
			exactReleaseCandidate(releases, capabilities, guid, params.IndexerID, lidarrReleaseCandidates), guid)

	default:
		return &MutationNotStartedError{Detail: "media_type must be \"movie\", \"tv\", \"book\", or \"music\""}
	}
}

func exactReleaseCandidate[T any](releases []T, capabilities []releaseCapability, guid string, indexerID int, render func([]T) []ReleaseCandidate) ReleaseCandidate {
	for i, capability := range capabilities {
		if capability.guid == guid && capability.indexerID == indexerID {
			candidate := render(releases[i : i+1])[0]
			candidate.Title = safeReleaseText(candidate.Title, capabilities)
			candidate.Indexer = safeReleaseText(candidate.Indexer, capabilities)
			candidate.Protocol = safeReleaseText(candidate.Protocol, capabilities)
			candidate.Quality = safeReleaseText(candidate.Quality, capabilities)
			candidate.Rejections = safeReleaseRejections(candidate.Rejections, capabilities)
			return candidate
		}
	}
	return ReleaseCandidate{}
}
