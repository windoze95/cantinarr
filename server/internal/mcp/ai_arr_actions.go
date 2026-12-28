package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/lidarr"
	"github.com/windoze95/cantinarr-server/internal/radarr"
	"github.com/windoze95/cantinarr-server/internal/secrets"
	"github.com/windoze95/cantinarr-server/internal/sonarr"
)

type aiMediaAction struct {
	InstanceID    string `json:"instance_id"`
	MediaType     string `json:"media_type"`
	TmdbID        int    `json:"tmdb_id,omitempty"`
	SeasonNumber  *int   `json:"season_number,omitempty"`
	EpisodeNumber *int   `json:"episode_number,omitempty"`
	AiredOnly     bool   `json:"aired_only,omitempty"`
	AuthorID      int    `json:"author_id,omitempty"`
	BookID        int    `json:"book_id,omitempty"`
	ArtistID      int    `json:"artist_id,omitempty"`
	AlbumID       int    `json:"album_id,omitempty"`
}

type aiQueueTarget struct {
	InstanceID string `json:"instance_id"`
	MediaType  string `json:"media_type"`
	QueueID    int    `json:"queue_id"`
}

func actionTarget(kind string, raw json.RawMessage) (string, string, error) {
	var target struct {
		Service    string `json:"service"`
		MediaType  string `json:"media_type"`
		InstanceID string `json:"instance_id"`
	}
	if len(raw) > maxCustomFormatPayloadBytes+4096 || json.Unmarshal(raw, &target) != nil {
		return "", "", fmt.Errorf("invalid action input")
	}
	if kind == "upsert_custom_format" {
		return target.Service, target.InstanceID, nil
	}
	service := map[string]string{"movie": "radarr", "tv": "sonarr", "book": "chaptarr", "music": "lidarr"}[target.MediaType]
	if service == "" {
		return "", "", fmt.Errorf("media_type must be movie, tv, book, or music")
	}
	return service, target.InstanceID, nil
}

func (s *ToolServer) prepareAIAction(ctx context.Context, reader settingsReader, kind string, raw json.RawMessage,
	actor CallContext, service, instanceID, instanceName string, binding instance.ArrSettingsFingerprint,
) (preparedAIAction, error) {
	switch kind {
	case "upsert_custom_format":
		return s.prepareCustomFormatApproval(ctx, reader, raw, actor, service, instanceID, instanceName, binding)
	case "trigger_search", "rescan_media":
		return prepareMediaAction(reader, kind, raw)
	case "grab_release":
		return prepareReleaseAction(reader, raw)
	case "remove_queue_item", "remediate_queue_item", "execute_manual_import":
		return prepareQueueAction(reader, kind, raw)
	default:
		return preparedAIAction{}, fmt.Errorf("unsupported review action")
	}
}

func reviewedDispatch(dispatch func() error) func(context.Context, func() error) (int64, error) {
	return func(_ context.Context, guard func() error) (int64, error) {
		if err := guard(); err != nil {
			return 0, &MutationNotStartedError{Detail: err.Error(), Cause: err}
		}
		return 0, dispatch()
	}
}

func prepareReleaseAction(reader settingsReader, raw json.RawMessage) (preparedAIAction, error) {
	var input scopedReleaseGrabParams
	if err := decodeStrictToolInput(raw, &input); err != nil {
		return preparedAIAction{}, err
	}
	rc, _ := reader.(*radarr.Client)
	sc, _ := reader.(*sonarr.Client)
	cc, _ := reader.(*chaptarr.Client)
	lc, _ := reader.(*lidarr.Client)
	var plan preparedAIAction
	err := resolveScopedRelease(rc, sc, cc, lc, input, func(target string, identity any, candidate ReleaseCandidate, guid string) error {
		if candidate.Reference != input.GUID || candidate.Title == "" {
			return fmt.Errorf("could not verify the selected release")
		}
		diff := []string{
			fmt.Sprintf("Send %q to the download client for %q.", candidate.Title, target),
			"Release reference: " + candidate.Reference,
			fmt.Sprintf("Indexer: %s (#%d). Quality: %s. Protocol: %s. Size: %d bytes.",
				candidate.Indexer, candidate.IndexerID, candidate.Quality, candidate.Protocol, candidate.Size),
		}
		if candidate.Rejected {
			diff = append(diff, "The service flags this release: "+strings.Join(candidate.Rejections, "; "))
		}
		var err error
		plan, err = aiActionPlan(target, diff, []any{input, identity, candidate, guid}, reviewedDispatch(func() error {
			_, err := GrabReleaseHelper(rc, sc, cc, lc, input.MediaType, guid, input.IndexerID, 0)
			return err
		}))
		return err
	})
	return plan, err
}

type aiQueueIdentity struct {
	QueueID, ParentID, MediaID        int
	Title, Client, Download, Protocol string
	Added                             *time.Time
}

type queueActionClient interface {
	RemoveQueueItem(id int, removeFromClient, blocklist, skipRedownload, changeCategory bool) error
	GetFailedDownloadPolicySetting() (*bool, error)
	GetPostImportCategory(name string) (string, error)
}

func prepareQueueAction(reader settingsReader, kind string, raw json.RawMessage) (preparedAIAction, error) {
	var target aiQueueTarget
	var operation string
	switch kind {
	case "execute_manual_import":
		var input struct {
			aiQueueTarget
			Force bool `json:"force"`
		}
		if err := decodeStrictToolInput(raw, &input); err != nil {
			return preparedAIAction{}, err
		}
		return prepareImportAction(reader, input.aiQueueTarget, input.Force)
	case "remove_queue_item":
		var input struct {
			aiQueueTarget
			Blocklist bool `json:"blocklist"`
		}
		if err := decodeStrictToolInput(raw, &input); err != nil {
			return preparedAIAction{}, err
		}
		target, operation = input.aiQueueTarget, "remove"
		if input.Blocklist {
			operation = "blocklist_search"
		}
	case "remediate_queue_item":
		var input struct {
			aiQueueTarget
			Action string `json:"action"`
		}
		if err := decodeStrictToolInput(raw, &input); err != nil {
			return preparedAIAction{}, err
		}
		target, operation = input.aiQueueTarget, input.Action
	}
	if target.QueueID <= 0 {
		return preparedAIAction{}, fmt.Errorf("queue_id must be positive")
	}
	switch operation {
	case "remove", "blocklist_search", "blocklist_only", "change_category":
	default:
		return preparedAIAction{}, fmt.Errorf("unknown queue action")
	}
	client, ok := reader.(queueActionClient)
	if !ok {
		return preparedAIAction{}, fmt.Errorf("this service cannot manage queue items")
	}
	var identity aiQueueIdentity
	switch c := reader.(type) {
	case *radarr.Client:
		item, err := findRadarrQueueItem(c, target.QueueID)
		if err != nil || item == nil {
			return preparedAIAction{}, fmt.Errorf("could not find the reviewed movie download")
		}
		identity = aiQueueIdentity{item.ID, 0, item.MovieID, item.Title, item.DownloadClient, item.DownloadID, item.Protocol, item.Added}
	case *sonarr.Client:
		item, effective, _, err := ResolveSonarrQueueAction(c, target.QueueID, operation)
		if err != nil {
			return preparedAIAction{}, err
		}
		operation = effective
		identity = aiQueueIdentity{item.ID, item.SeriesID, item.EpisodeID, item.Title, item.DownloadClient, item.DownloadID, item.Protocol, item.Added}
	case *chaptarr.Client:
		item, err := findChaptarrQueueItem(c, target.QueueID)
		if err != nil || item == nil {
			return preparedAIAction{}, fmt.Errorf("could not find the reviewed book download")
		}
		identity = aiQueueIdentity{item.ID, item.AuthorID, item.BookID, item.Title, item.DownloadClient, item.DownloadID, item.Protocol, item.Added}
	case *lidarr.Client:
		item, err := findLidarrQueueItem(c, target.QueueID)
		if err != nil || item == nil {
			return preparedAIAction{}, fmt.Errorf("could not find the reviewed music download")
		}
		identity = aiQueueIdentity{item.ID, item.ArtistID, item.AlbumID, item.Title, item.DownloadClient, item.DownloadID, item.Protocol, item.Added}
	}
	if identity.Download == "" || identity.Title == "" {
		return preparedAIAction{}, fmt.Errorf("the queue item has no verifiable download identity")
	}
	diff := []string{fmt.Sprintf("Queue item #%d: %q (%s)", identity.QueueID, identity.Title, identity.Client)}
	keepDownload := operation == "change_category"
	blocklist := operation == "blocklist_search" || operation == "blocklist_only"
	skipRedownload := operation == "blocklist_only"
	var category string
	var autoReplace *bool
	switch operation {
	case "change_category":
		var err error
		category, err = client.GetPostImportCategory(identity.Client)
		if err != nil || secrets.RedactText(category) != category {
			return preparedAIAction{}, fmt.Errorf("could not verify the post-import category safely")
		}
		diff = append(diff, fmt.Sprintf("Remove the queue entry and keep the download in post-import category %q.", category))
	case "remove":
		diff = append(diff, "Remove the queue entry and delete the download from the client.")
	case "blocklist_only":
		diff = append(diff, "Remove the queue entry, delete the download and blocklist the release without starting a replacement search.")
	case "blocklist_search":
		var err error
		autoReplace, err = client.GetFailedDownloadPolicySetting()
		if err != nil || autoReplace == nil {
			return preparedAIAction{}, fmt.Errorf("could not verify the service's failed-download settings")
		}
		diff = append(diff, "Remove the queue entry, delete the download and blocklist the release.")
		if *autoReplace {
			diff = append(diff, "This service is configured to look for a replacement.")
		} else {
			diff = append(diff, "This service is not configured to look for a replacement.")
		}
	}
	witness := []any{identity, operation, category}
	if autoReplace != nil {
		// Older previews could not distinguish an absent setting from false.
		witness = append(witness, *autoReplace)
	}
	return aiActionPlan(identity.Title, diff, witness, reviewedDispatch(func() error {
		return client.RemoveQueueItem(identity.QueueID, !keepDownload, blocklist, skipRedownload, keepDownload)
	}))
}

func libraryReviewTitle(title string, libraryID, year int) string {
	if year > 0 {
		title += fmt.Sprintf(" (%d)", year)
	}
	return fmt.Sprintf("%s · library ID #%d", title, libraryID)
}

func mediaReleaseYear(date *time.Time) int {
	if date == nil || date.IsZero() {
		return 0
	}
	return date.Year()
}

func prepareMediaAction(reader settingsReader, kind string, raw json.RawMessage) (preparedAIAction, error) {
	var input aiMediaAction
	if err := decodeStrictToolInput(raw, &input); err != nil {
		return preparedAIAction{}, err
	}
	rescan := kind == "rescan_media"
	hasTVScope := input.SeasonNumber != nil || input.EpisodeNumber != nil || input.AiredOnly
	if (rescan || input.MediaType != "tv") && hasTVScope ||
		input.SeasonNumber != nil && *input.SeasonNumber < 0 ||
		input.EpisodeNumber != nil && (input.SeasonNumber == nil || *input.EpisodeNumber <= 0) ||
		input.AiredOnly && input.SeasonNumber == nil {
		return preparedAIAction{}, fmt.Errorf("invalid season or episode scope")
	}
	var title, scope string
	var libraryID, year int
	var identity any
	var run, importPass func() error
	switch c := reader.(type) {
	case *radarr.Client:
		if input.TmdbID <= 0 || input.BookID != 0 || input.AlbumID != 0 || input.AuthorID != 0 || input.ArtistID != 0 {
			return preparedAIAction{}, fmt.Errorf("a movie action requires a TMDB movie ID")
		}
		movie, err := c.GetVerifiedMovieByTMDB(input.TmdbID)
		if err != nil || movie == nil || movie.ID <= 0 || movie.TmdbID != input.TmdbID {
			return preparedAIAction{}, fmt.Errorf("could not verify the movie in this library")
		}
		title, identity, scope = movie.Title, movie, "this movie"
		libraryID, year = movie.ID, movie.Year
		run = func() error { return c.TriggerMoviesSearch([]int{movie.ID}) }
		if rescan {
			run = func() error { return c.RescanMovie(movie.ID) }
			importPass = c.ProcessMonitoredDownloads
		}
	case *sonarr.Client:
		if input.TmdbID <= 0 || input.BookID != 0 || input.AlbumID != 0 || input.AuthorID != 0 || input.ArtistID != 0 {
			return preparedAIAction{}, fmt.Errorf("a TV action requires a TMDB series ID")
		}
		series, err := verifiedAISeries(c, input.TmdbID)
		if err != nil {
			return preparedAIAction{}, fmt.Errorf("could not verify the series in this library")
		}
		title, identity, scope = series.Title, []any{series.ID, series.TvdbID, series.TmdbID, series.QualityProfileID, series.RootFolderPath}, "this series"
		libraryID, year = series.ID, series.Year
		if rescan {
			run = func() error { return c.RescanSeries(series.ID) }
			importPass = c.ProcessMonitoredDownloads
			break
		}
		scope, run, identity, err = planTVSearch(c, series, input, identity)
		if err != nil {
			return preparedAIAction{}, err
		}
	case *chaptarr.Client:
		if input.TmdbID != 0 || input.ArtistID != 0 || input.AlbumID != 0 || (input.AuthorID > 0) == (input.BookID > 0) || rescan && input.BookID != 0 {
			return preparedAIAction{}, fmt.Errorf("select one book or author; rescan requires an author")
		}
		if input.BookID > 0 {
			book, err := c.GetBook(input.BookID)
			if err != nil || book == nil || book.ID != input.BookID {
				return preparedAIAction{}, fmt.Errorf("could not verify the book in this library")
			}
			title, identity, scope = book.Title, []any{book.ID, book.ForeignBookID, book.AuthorID, book.MediaType, book.Monitored}, "this book"
			libraryID, year = book.ID, mediaReleaseYear(book.ReleaseDate)
			run = func() error { return c.TriggerBookSearch([]int{book.ID}) }
			break
		}
		author, err := c.GetAuthor(input.AuthorID)
		if err != nil || author == nil || author.ID != input.AuthorID {
			return preparedAIAction{}, fmt.Errorf("could not verify the author in this library")
		}
		title, identity, scope = author.AuthorName, author, "all monitored books by this author"
		libraryID = author.ID
		run = func() error { return c.TriggerAuthorSearch(author.ID) }
		if rescan {
			scope = "this author"
			run = func() error { return c.RescanAuthor(author.ID) }
			importPass = c.ProcessMonitoredDownloads
		} else {
			books, err := c.GetBooks(author.ID)
			if err != nil {
				return preparedAIAction{}, err
			}
			identity = []any{author, books}
		}
	case *lidarr.Client:
		if input.TmdbID != 0 || input.AuthorID != 0 || input.BookID != 0 || (input.ArtistID > 0) == (input.AlbumID > 0) || rescan && input.AlbumID != 0 {
			return preparedAIAction{}, fmt.Errorf("select one album or artist; rescan requires an artist")
		}
		if input.AlbumID > 0 {
			album, err := c.GetAlbum(input.AlbumID)
			if err != nil || album == nil || album.ID != input.AlbumID {
				return preparedAIAction{}, fmt.Errorf("could not verify the album in this library")
			}
			title, identity, scope = album.Title, []any{album.ID, album.ForeignAlbumID, album.ArtistID, album.Monitored}, "this album"
			libraryID, year = album.ID, mediaReleaseYear(album.ReleaseDate)
			run = func() error { return c.TriggerAlbumSearch([]int{album.ID}) }
			break
		}
		artist, err := c.GetArtist(input.ArtistID)
		if err != nil || artist == nil || artist.ID != input.ArtistID {
			return preparedAIAction{}, fmt.Errorf("could not verify the artist in this library")
		}
		title, identity, scope = artist.ArtistName, artist, "all monitored albums by this artist"
		libraryID = artist.ID
		run = func() error { return c.TriggerArtistSearch(artist.ID) }
		if rescan {
			scope = "this artist"
			run = func() error { return c.RescanArtist(artist.ID) }
			importPass = c.ProcessMonitoredDownloads
		} else {
			albums, err := c.GetAlbumsForArtist(artist.ID)
			if err != nil {
				return preparedAIAction{}, err
			}
			identity = []any{artist, albums}
		}
	}
	if title == "" || libraryID <= 0 || run == nil {
		return preparedAIAction{}, fmt.Errorf("the selected library target could not be verified")
	}
	title = libraryReviewTitle(title, libraryID, year)
	diff := []string{fmt.Sprintf("Start an automatic search for %s (%q). Matching releases may download.", scope, title)}
	execute := reviewedDispatch(run)
	if importPass != nil {
		diff = []string{fmt.Sprintf("Rescan the files for %s (%q).", scope, title),
			"Then process monitored downloads across this entire instance, which can import other titles."}
		execute = func(_ context.Context, guard func() error) (int64, error) {
			if err := guard(); err != nil {
				return 0, &MutationNotStartedError{Detail: err.Error(), Cause: err}
			}
			if err := run(); err != nil {
				return 0, err
			}
			if err := guard(); err != nil {
				return 0, &PartialMutationError{Completed: "rescan accepted", Pending: "monitored-download processing", Err: err}
			}
			if err := importPass(); err != nil {
				return 0, &PartialMutationError{Completed: "the rescan was accepted", Pending: "confirming monitored-download processing", Err: err}
			}
			return 0, nil
		}
	}
	return aiActionPlan(title, diff, []any{input, identity}, execute)
}

func planTVSearch(client *sonarr.Client, series *sonarr.Series, input aiMediaAction, identity any) (string, func() error, any, error) {
	var episodes []sonarr.Episode
	var err error
	if input.SeasonNumber != nil {
		episodes, err = client.GetEpisodes(series.ID, *input.SeasonNumber)
	} else {
		episodes, err = client.GetAllEpisodes(series.ID)
	}
	if err != nil {
		return "", nil, nil, err
	}
	var scope []sonarr.Episode
	var ids []int
	var labels []string
	slices.SortFunc(episodes, func(a, b sonarr.Episode) int {
		if a.SeasonNumber != b.SeasonNumber {
			return a.SeasonNumber - b.SeasonNumber
		}
		return a.EpisodeNumber - b.EpisodeNumber
	})
	now := time.Now()
	for _, episode := range episodes {
		if input.SeasonNumber != nil && episode.SeasonNumber != *input.SeasonNumber ||
			input.EpisodeNumber != nil && episode.EpisodeNumber != *input.EpisodeNumber {
			continue
		}
		if episode.ID <= 0 || episode.SeriesID != series.ID || episode.SeasonNumber < 0 || episode.EpisodeNumber <= 0 {
			return "", nil, nil, fmt.Errorf("could not verify a search episode's library identity")
		}
		scope = append(scope, episode)
		if input.AiredOnly && input.EpisodeNumber == nil && (episode.AirDateUtc == nil || episode.AirDateUtc.After(now) || episode.HasFile) {
			continue
		}
		ids = append(ids, episode.ID)
		labels = append(labels, fmt.Sprintf("S%02dE%02d", episode.SeasonNumber, episode.EpisodeNumber))
	}
	if len(ids) == 0 || input.EpisodeNumber != nil && len(ids) != 1 {
		return "", nil, nil, fmt.Errorf("no unambiguous episodes matched the search scope")
	}
	witness := []any{identity, scope, ids}
	if input.EpisodeNumber != nil || input.AiredOnly {
		return strings.Join(labels, ", "), func() error { return client.TriggerEpisodeSearch(ids) }, witness, nil
	}
	if input.SeasonNumber != nil {
		return fmt.Sprintf("season %d", *input.SeasonNumber), func() error { return client.TriggerSeasonSearch(series.ID, *input.SeasonNumber) }, witness, nil
	}
	return "all monitored episodes in this series", func() error { return client.TriggerSeriesSearch(series.ID) }, witness, nil
}

func verifiedAISeries(client *sonarr.Client, tmdbID int) (*sonarr.Series, error) {
	series, err := client.GetAllSeries()
	if err != nil {
		return nil, err
	}
	var found *sonarr.Series
	for i := range series {
		if series[i].TmdbID != tmdbID {
			continue
		}
		if found != nil || series[i].ID <= 0 {
			return nil, fmt.Errorf("the series identity is ambiguous")
		}
		found = &series[i]
	}
	if found == nil {
		return nil, fmt.Errorf("the series is not in this library")
	}
	return found, nil
}

func prepareImportAction(reader settingsReader, input aiQueueTarget, force bool) (preparedAIAction, error) {
	if input.QueueID <= 0 {
		return preparedAIAction{}, fmt.Errorf("queue_id must be positive")
	}
	rc, _ := reader.(*radarr.Client)
	sc, _ := reader.(*sonarr.Client)
	cc, _ := reader.(*chaptarr.Client)
	lc, _ := reader.(*lidarr.Client)
	var prepared preparedAIAction
	_, err := manualImport(rc, sc, cc, lc, input.MediaType, input.QueueID, force, nil,
		func(queue aiQueueIdentity, mode string, candidates, files any, dispatch func() error) error {
			diff := []string{fmt.Sprintf("Import files from %q (queue #%d), mode: %s. This can replace existing files at the listed mappings.", queue.Title, queue.QueueID, mode)}
			if force {
				diff = append(diff, "Force import: permanent rejections will be overridden.")
			}
			payload, err := json.Marshal(files)
			if err != nil {
				return err
			}
			var records []map[string]json.RawMessage
			if err := json.Unmarshal(payload, &records); err != nil {
				return err
			}
			paths := map[string]bool{}
			for _, file := range records {
				var path, download string
				_ = json.Unmarshal(file["path"], &path)
				_ = json.Unmarshal(file["downloadId"], &download)
				if path == "" || paths[path] || download != "" && download != queue.Download {
					return fmt.Errorf("could not verify that each reviewed file belongs to this download")
				}
				paths[path] = true
				delete(file, "downloadId")
				for _, key := range []string{"movieId", "seriesId", "authorId", "bookId", "artistId", "albumId"} {
					if raw, present := file[key]; present {
						var id int
						if json.Unmarshal(raw, &id) != nil || id <= 0 {
							return fmt.Errorf("could not verify the import mapping for %q", path)
						}
					}
				}
				label, err := json.Marshal(file)
				if err != nil {
					return err
				}
				diff = append(diff, string(label))
			}
			prepared, err = aiActionPlan(queue.Title, diff, []any{queue, mode, force, candidates, files}, reviewedDispatch(dispatch))
			return err
		})
	return prepared, err
}
