package request

import (
	"context"
	"errors"
	"net/http"

	"github.com/windoze95/cantinarr-server/internal/lidarr"
	"github.com/windoze95/cantinarr-server/internal/transporterr"
)

var (
	errMusicHydrating       = errors.New("waiting for the requested album's tracks")
	errMusicTargetChanged   = errors.New("the requested album changed before search")
	errMusicSearchUncertain = errors.New("the first album search could not be confirmed")
)

// A blank phase (including every pre-upgrade row) owes no search. Record
// intent only for the delivery that actually attempts an add or monitor.
type musicDelivery struct {
	s           *Service
	ctx         context.Context
	requestID   int64
	lease       string
	client      *lidarr.Client
	beforeWrite func() error

	phase, group, attempt string
	albumID, commandID    int
}

func (d *musicDelivery) load() error {
	return d.s.db.QueryRow(`SELECT music_search_phase,canonical_foreign_id,book_record_id,music_search_attempt,music_search_command
		FROM request_dispatch WHERE request_id=? AND format='' AND lease_token=?`, d.requestID, d.lease).
		Scan(&d.phase, &d.group, &d.albumID, &d.attempt, &d.commandID)
}

func (d *musicDelivery) save(phase, attempt string, commandID int) error {
	res, err := d.s.db.Exec(`UPDATE request_dispatch SET music_search_phase=?,canonical_foreign_id=?,book_record_id=?,music_search_attempt=?,music_search_command=?
		WHERE request_id=? AND format='' AND state='processing' AND lease_token=?`, phase, d.group, d.albumID, attempt, commandID, d.requestID, d.lease)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("music delivery lease no longer held")
	}
	d.phase, d.attempt, d.commandID = phase, attempt, commandID
	return nil
}

// Persist the phase at the actual HTTP write boundary, after the requester's
// grant, destination, cancellation and lease checks. A guard refusal must not
// look like an accepted add or an uncertain command.
func (d *musicDelivery) writer(phase, attempt string) *lidarr.Client {
	return d.client.WithMutationGuard(func() error {
		if err := d.beforeWrite(); err != nil {
			return err
		}
		return d.save(phase, attempt, 0)
	})
}

func rejectedMusicWrite(err error) bool {
	var e *transporterr.Upstream
	if !errors.As(err, &e) {
		return false
	}
	// Limit replay to explicit rejections. A timeout or an intermediary's
	// nonstandard "client closed request" status can hide an accepted POST.
	switch e.Status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		return true
	}
	return false
}

// A rejected library write did not earn a first search. On retry, evaluate
// the current library normally, including anything a competing add created.
func (d *musicDelivery) clearLibraryIntent() error {
	d.group, d.albumID = "", 0
	return d.save("", "", 0)
}

func (d *musicDelivery) search(r *resolvedRequest) (string, string, error) {
	if d.albumID <= 0 || d.group == "" {
		return "", "", errMusicTargetChanged
	}
	r.noteBookRecord("", d.albumID, d.group)
	if d.commandID > 0 {
		return StatusRequested, r.title, nil
	}
	if d.phase == "submitting" {
		// Never submit again on this branch, including after a user taps Retry.
		return d.reconcileSearch(r.title)
	}
	queue, err := d.client.GetQueueDetailed()
	if err != nil {
		return "", "", err
	}
	album, err := d.client.GetAlbum(d.albumID)
	if err != nil {
		return "", "", err
	}
	if album == nil || album.ID != d.albumID || album.ForeignAlbumID != d.group {
		return "", "", errMusicTargetChanged
	}
	if albumComplete(*album) {
		return StatusAvailable, album.Title, nil
	}
	if !album.Monitored || (album.Artist != nil && !album.Artist.Monitored) {
		return "", "", errMusicTargetChanged
	}
	for _, item := range queue {
		if item.AlbumID == album.ID {
			// Even a stuck download already belongs to Lidarr. Do not issue a
			// second acquisition command for it.
			if musicQueueItemDownloading(item) {
				return StatusDownloading, album.Title, nil
			}
			return StatusRequested, album.Title, nil
		}
	}
	if album.Statistics.TotalTrackCount <= 0 {
		return "", "", errMusicHydrating
	}

	attempt := leaseToken() // public, random correlation ID; never the lease credential
	id, err := d.writer("submitting", attempt).SubmitRequestSearch(album.ID, attempt)
	if err != nil {
		if d.phase != "submitting" { // no HTTP write passed the guard
			return "", "", err
		}
		if rejectedMusicWrite(err) {
			if e := d.save("ready", "", 0); e != nil {
				return "", "", e
			}
			return "", "", err
		}
		return d.reconcileSearch(album.Title)
	}
	return d.acceptSearch(id, album.Title, album.Statistics.TrackFileCount > 0)
}

func (d *musicDelivery) reconcileSearch(title string) (string, string, error) {
	id, err := d.client.FindRequestSearch(d.albumID, d.attempt)
	if err != nil {
		return "", "", err // retry the read, not the POST
	}
	if id == 0 {
		return "", "", errMusicSearchUncertain
	}
	return d.acceptSearch(id, title, false)
}

func (d *musicDelivery) acceptSearch(id int, title string, partial bool) (string, string, error) {
	if err := d.save("submitted", d.attempt, id); err != nil {
		return "", "", err
	}
	if partial {
		return StatusPartial, title, nil
	}
	return StatusRequested, title, nil
}
