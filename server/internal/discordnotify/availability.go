package discordnotify

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Aggregate file statistics can stay unchanged when episode identities change.
// Limit the fast path even when the provider's observation key is unchanged.
const availabilityRefreshInterval = 5 * time.Minute

// downloadHold bounds how long a TV request's new episodes wait for Sonarr to
// finish downloading the show, counted from when Cantinarr handed the request
// to Sonarr. A whole series fits well within it, and a download that never
// finishes cannot keep the request from being announced.
const downloadHold = 24 * time.Hour

// Publish a completed sweep as a unit. A settings save can use its receipts
// without waiting for provider I/O or inheriting a stale baseline after boot.
type scanBaseline struct {
	reads  map[int64]time.Time
	epochs map[string]int64
}

func (s *Service) lastBaseline() scanBaseline {
	s.baselineMu.Lock()
	defer s.baselineMu.Unlock()
	return s.baseline
}

// Keep the activation number outside the credential so a reset cannot reuse it.
func (s *Service) startAvailability(tx *sql.Tx, c *configuration) error {
	err := tx.QueryRow(`INSERT INTO settings(key,value) VALUES(?,?)
	ON CONFLICT(key) DO UPDATE SET value=MAX(CAST(value AS INTEGER)+1,CAST(excluded.value AS INTEGER))
	RETURNING value`, settingsKeys[c.destination]+"_epoch", c.AvailabilityEpoch+1).Scan(&c.AvailabilityEpoch)
	if err != nil {
		return err
	}
	if err = tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM request_log`).Scan(&c.AvailabilityFloor); err != nil || c.AvailabilityEpoch != 1 {
		return err
	}
	// A first-time watcher can start from already observed units. After a
	// mute, reset or target change its first read establishes a fresh baseline.
	baseline := s.lastBaseline()
	var recent []int64
	now := s.now()
	for id, at := range baseline.reads {
		if age := now.Sub(at); age >= 0 && age < availabilityRefreshInterval {
			recent = append(recent, id)
		}
	}
	if len(recent) == 0 {
		return nil
	}
	active, err := s.watching(tx)
	if err != nil {
		return err
	}
	for _, other := range active {
		epoch, observed := baseline.epochs[other.destination]
		if other.destination != c.destination && observed && epoch == other.AvailabilityEpoch {
			t := tables(other.destination)
			ids, _ := json.Marshal(recent)
			return c.storeReceipts(tx, `SELECT request_id,?,seen,observed_key FROM `+t.receipts+` WHERE `+t.owner+`=? AND epoch=? AND request_id IN (SELECT value FROM json_each(?))`, c.AvailabilityEpoch, other.destination, epoch, string(ids))
		}
	}
	return nil
}

func (c configuration) storeReceipts(tx *sql.Tx, selection string, args ...any) error {
	if c.destination == destinationDiscord {
		_, err := tx.Exec(`INSERT OR REPLACE INTO discord_availability(request_id,epoch,seen,observed_key) `+selection, args...)
		return err
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO channel_availability(destination,request_id,epoch,seen,observed_key) SELECT ?,r.* FROM (`+selection+`) r`, append([]any{c.destination}, args...)...)
	return err
}

func (s *Service) observeAvailability(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if s.source != nil {
			err := s.scanAvailability(ctx)
			s.errorMu.Lock()
			s.availabilityError = ""
			if err != nil && ctx.Err() == nil {
				s.availabilityError = "Some requested content could not be checked. A library could not be read, or a TV match needs attention in Request Defaults > TV matches. Missed availability is announced once it can be checked."
			}
			s.errorMu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.observeWake:
		}
	}
}

func (s *Service) scanAvailability(ctx context.Context) error {
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	previous := s.lastBaseline()
	next := scanBaseline{reads: make(map[int64]time.Time), epochs: make(map[string]int64)}
	defer func() {
		s.baselineMu.Lock()
		s.baseline = next
		s.baselineMu.Unlock()
	}()
	// One observer serves every destination that posts availability.
	watching, err := s.watching(s.db)
	if err != nil || len(watching) == 0 || s.source == nil {
		return err
	}
	type watcher struct {
		config configuration
		key    string
	}
	due := make(map[int64][]watcher)
	var lastErr error
	for _, c := range watching {
		t := tables(c.destination)
		rows, err := s.db.Query(`SELECT r.id,COALESCE(a.observed_key,'') FROM request_log r
	LEFT JOIN `+t.receipts+` a ON a.request_id=r.id AND a.epoch=? AND `+t.owner+`=?
	WHERE r.status!='denied' AND r.instance_id IS NOT NULL AND NOT (a.request_id IS NOT NULL AND (
	 (r.media_type IN ('movie','music') AND json_array_length(a.seen)>0) OR
	 (r.media_type='book' AND json_array_length(a.seen)>=CASE WHEN r.book_format='both' OR COALESCE(r.book_format,'')='' THEN 2 ELSE 1 END)))`, c.AvailabilityEpoch, c.destination)
		if err != nil {
			lastErr = err
			continue
		}
		for rows.Next() {
			var id int64
			var key string
			if err = rows.Scan(&id, &key); err != nil {
				break
			}
			due[id] = append(due[id], watcher{c, key})
		}
		if err == nil {
			err = rows.Err()
		}
		if err != nil {
			lastErr = err
		} else {
			next.epochs[c.destination] = c.AvailabilityEpoch
		}
		rows.Close()
	}
	// Only retain active requests. A restart has no recent full reads, so a
	// persisted key alone never prevents checking the library again.
	for _, id := range slices.Sorted(maps.Keys(due)) {
		if err = ctx.Err(); err != nil {
			return err
		}
		key, e := s.source.DiscordObservationKey(ctx, id)
		if e != nil {
			if !errors.Is(e, ErrUnverifiable) && !errors.Is(e, ErrDeferred) {
				lastErr = e
			}
			continue
		}
		last := previous.reads[id]
		age := s.now().Sub(last)
		unchanged := key != ""
		for _, w := range due[id] {
			unchanged = unchanged && key == w.key
		}
		if unchanged && !last.IsZero() && age >= 0 && age < availabilityRefreshInterval {
			next.reads[id] = last
			continue
		}
		// Never pair a new digest key with an older cached episode snapshot.
		snapshot, e := s.source.DiscordAvailability(ctx, id, true)
		if errors.Is(e, ErrUnverifiable) || errors.Is(e, ErrDeferred) {
			continue
		}
		if e != nil {
			lastErr = e
			continue
		}
		next.reads[id] = s.now()
		watchers := []configuration{}
		for _, w := range due[id] {
			watchers = append(watchers, w.config)
		}
		held := s.waitingForDownload(ctx, id, snapshot, watchers)
		for _, w := range due[id] {
			if err := s.recordAvailability(w.config, id, snapshot, key, held); err != nil {
				lastErr = err
				delete(next.reads, id)
			}
		}
	}
	return lastErr
}

// waitingForDownload reports whether a TV request's new episodes wait because
// Sonarr is still downloading the show, so a whole series is one post. Only
// the first downloadHold after delivery waits, and a check that fails
// announces as before. Nothing is asked of Sonarr without a new episode.
func (s *Service) waitingForDownload(ctx context.Context, id int64, snapshot Availability, watchers []configuration) bool {
	source, ok := s.source.(interface {
		DiscordDownloading(context.Context, int64) (bool, error)
	})
	if !ok || snapshot.Subject.MediaType != "tv" || snapshot.Baseline || len(snapshot.Units) == 0 {
		return false
	}
	var delivered int64
	err := s.db.QueryRow(`SELECT COALESCE(CAST(strftime('%s',COALESCE(completed_at,requested_at)) AS INTEGER),0) FROM request_log WHERE id=?`, id).Scan(&delivered)
	if err != nil || delivered <= 0 || !s.now().Before(time.Unix(delivered, 0).Add(downloadHold)) {
		return false
	}
	owed := false
	for _, c := range watchers {
		owed = owed || s.unannounced(c, id, snapshot.Units)
	}
	if !owed {
		return false
	}
	downloading, err := source.DiscordDownloading(ctx, id)
	return err == nil && downloading
}

// unannounced reports whether a read holds a unit the destination has not
// recorded. A request older than the activation announces nothing on its
// first read.
func (s *Service) unannounced(c configuration, id int64, units []Unit) bool {
	t := tables(c.destination)
	var raw string
	err := s.db.QueryRow(`SELECT seen FROM `+t.receipts+` WHERE request_id=? AND `+t.owner+`=? AND epoch=?`, id, c.destination, c.AvailabilityEpoch).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return id > c.AvailabilityFloor
	}
	seen := []Unit{}
	if err != nil || json.Unmarshal([]byte(raw), &seen) != nil {
		return false
	}
	keys := map[string]bool{}
	for _, unit := range seen {
		keys[unit.Key] = true
	}
	for _, unit := range units {
		if !keys[unit.Key] {
			return true
		}
	}
	return false
}

// recordAvailability files a read's new units. held leaves owed units new
// while Sonarr finishes the show; a request that has announced before posts
// later episodes only with a season premiere.
func (s *Service) recordAvailability(observed configuration, id int64, snapshot Availability, key string, held bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	c, err := s.readDestination(tx, observed.destination)
	if errors.Is(err, errUnreadableDestination) {
		return nil
	}
	if err != nil || !c.Enabled || !c.Events[RequestAvailable] || c.Revision != observed.Revision || c.AvailabilityEpoch != observed.AvailabilityEpoch {
		return err
	}
	t := tables(c.destination)
	var epoch int64
	var raw, stored string
	err = tx.QueryRow(`SELECT epoch,seen,observed_key FROM `+t.receipts+` WHERE request_id=? AND `+t.owner+`=?`, id, c.destination).Scan(&epoch, &raw, &stored)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	initial := err == sql.ErrNoRows || epoch != c.AvailabilityEpoch
	seen := []Unit{}
	if !initial {
		if err = json.Unmarshal([]byte(raw), &seen); err != nil {
			return err
		}
	}
	announced := len(seen) > 0
	keys := map[string]bool{}
	for _, unit := range seen {
		keys[unit.Key] = true
	}
	added := false
	novel := []Unit{}
	for _, unit := range snapshot.Units {
		if keys[unit.Key] {
			continue
		}
		// A new activation's first read, or a repair re-filing existing
		// work, only establishes the baseline.
		owed := !initial || (id > c.AvailabilityFloor && !snapshot.Baseline)
		if owed && held {
			continue
		}
		seen = append(seen, unit)
		keys[unit.Key] = true
		added = true
		if owed {
			novel = append(novel, unit)
		}
	}
	if announced && len(novel) > 0 {
		if novel, err = s.premieres(tx, c, snapshot.Subject, novel); err != nil {
			return err
		}
	}
	// An unchanged observation keeps its receipt: no write on every sweep.
	if !initial && !added && stored == key {
		return nil
	}
	data, _ := json.Marshal(seen)
	if err = c.storeReceipts(tx, `SELECT ?,?,?,?`, id, c.AvailabilityEpoch, string(data), key); err != nil {
		return err
	}
	if len(novel) > 0 {
		if err = s.batchAvailability(tx, c, snapshot.Subject, availabilityPart{RequestID: id, Units: novel}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// premieres keeps what an announced request may still post: the episodes of
// a season whose premiere arrived with them, and anything that is not an
// episode. A post that has not gone out yet still takes every new episode.
func (s *Service) premieres(tx *sql.Tx, c configuration, subject Subject, units []Unit) ([]Unit, error) {
	_, _, err := s.openBatch(tx, c, subject)
	if err == nil {
		return units, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	premiered := map[int]bool{}
	for _, unit := range units {
		if unit.Season > 0 && unit.Episode == 1 {
			premiered[unit.Season] = true
		}
	}
	kept := []Unit{}
	for _, unit := range units {
		if unit.Season <= 0 || unit.Episode <= 0 || premiered[unit.Season] {
			kept = append(kept, unit)
		}
	}
	return kept, nil
}

// availabilityGroup prefixes the event keys of one title's posts under the
// destination's current activation.
func availabilityGroup(c configuration, subject Subject) string {
	identity := fmt.Sprintf("%s:%s:%d:%s", subject.InstanceID, subject.MediaType, subject.TmdbID, subject.ForeignID)
	return fmt.Sprintf("available:%d:%x:", c.AvailabilityEpoch, sha256.Sum256([]byte(identity)))
}

// openBatch finds the title's post that is still inside its window.
func (s *Service) openBatch(tx *sql.Tx, c configuration, subject Subject) (rowID int64, raw string, err error) {
	t := tables(c.destination)
	window := int64(c.GroupingMinutes) * 60
	err = tx.QueryRow(`SELECT id,payload FROM `+t.outbox+` WHERE event_key LIKE ? AND `+t.owner+`=? AND revision=? AND status='pending' AND attempts=0 AND created_at>? ORDER BY id DESC LIMIT 1`, availabilityGroup(c, subject)+"%", c.destination, c.Revision, s.now().Unix()-window).Scan(&rowID, &raw)
	return rowID, raw, err
}

func (s *Service) batchAvailability(tx *sql.Tx, c configuration, subject Subject, part availabilityPart) error {
	now := s.now().Unix()
	window := int64(c.GroupingMinutes) * 60
	t := tables(c.destination)
	// The first arrival owns the destination's fixed window. Appending an
	// arrival never moves its deadline, including across process restarts.
	rowID, raw, err := s.openBatch(tx, c, subject)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		var a requestAlert
		if err = json.Unmarshal([]byte(raw), &a); err != nil {
			return err
		}
		a.Parts = append(a.Parts, part)
		data, _ := json.Marshal(a)
		_, err = tx.Exec(`UPDATE `+t.outbox+` SET payload=?,updated_at=? WHERE id=? AND status='pending'`, string(data), now, rowID)
		return err
	}
	a := requestAlert{Kind: RequestAvailable, Subject: subject, Title: subject.Title, MediaType: subject.MediaType, Parts: []availabilityPart{part}}
	return s.insertEvent(tx, c, fmt.Sprintf("%s%d:%d", availabilityGroup(c, subject), now, part.RequestID), a, now+window)
}
