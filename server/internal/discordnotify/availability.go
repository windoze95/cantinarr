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
// finish importing related episodes, counted from when Cantinarr handed the
// request to Sonarr. A download that never finishes cannot hold it forever.
const downloadHold = 24 * time.Hour

// Publish a completed sweep as a unit. A settings save can use its receipts
// without waiting for provider I/O or inheriting a stale baseline after boot.
type scanBaseline struct {
	reads  map[int64]availabilityRead
	epochs map[string]int64
}

type availabilityRead struct {
	at   time.Time
	held []Unit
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
	held := make(map[int64][]Unit)
	now := s.now()
	for id, read := range baseline.reads {
		if age := now.Sub(read.at); age >= 0 && age < availabilityRefreshInterval {
			recent = append(recent, id)
			if len(read.held) > 0 {
				held[id] = read.held
			}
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
			units, _ := json.Marshal(held)
			// A download hold leaves the original destination's receipt
			// empty. Seed the new destination without consuming the original
			// batch or replacing any cumulative seen history.
			return c.storeReceipts(tx, `SELECT request_id,?,
	CASE WHEN json_array_length(seen)=0 THEN COALESCE(json_extract(?, '$."' || request_id || '"'),seen) ELSE seen END,
	observed_key FROM `+t.receipts+` WHERE `+t.owner+`=? AND epoch=? AND request_id IN (SELECT value FROM json_each(?))`,
				c.AvailabilityEpoch, string(units), other.destination, epoch, string(ids))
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
	next := scanBaseline{reads: make(map[int64]availabilityRead), epochs: make(map[string]int64)}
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
	WHERE r.status!='denied' AND r.instance_id IS NOT NULL
	 AND (r.user_id IS NOT NULL OR (r.media_type='book' AND EXISTS(SELECT 1 FROM book_request_waiters w WHERE w.request_id=r.id)))
	 AND NOT (a.request_id IS NOT NULL AND (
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
		age := s.now().Sub(last.at)
		unchanged := key != ""
		for _, w := range due[id] {
			unchanged = unchanged && key == w.key
		}
		if unchanged && !last.at.IsZero() && age >= 0 && age < availabilityRefreshInterval {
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
		read := availabilityRead{at: s.now()}
		watchers := make([]configuration, 0, len(due[id]))
		for _, w := range due[id] {
			watchers = append(watchers, w.config)
		}
		held := s.waitingForDownload(ctx, id, snapshot, watchers)
		if held {
			read.held = slices.Clone(snapshot.Units)
		}
		next.reads[id] = read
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
// Sonarr is still downloading episodes in the saved scope. Only the first
// batch can wait, and an unavailable queue falls back to normal grouping.
func (s *Service) waitingForDownload(ctx context.Context, id int64, snapshot Availability, watchers []configuration) bool {
	source, ok := s.source.(interface {
		DiscordDownloading(context.Context, Availability) (bool, error)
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
		owed = owed || s.initialBatchOwed(c, id)
	}
	if !owed {
		return false
	}
	downloading, err := source.DiscordDownloading(ctx, snapshot)
	return err == nil && downloading
}

// Only hold a new request's first notification. Once availability was
// recorded (including a silent baseline), keep the normal grouping deadline.
// The receipt and first queued batch are committed together.
func (s *Service) initialBatchOwed(c configuration, id int64) bool {
	if id <= c.AvailabilityFloor {
		return false
	}
	t := tables(c.destination)
	var raw string
	err := s.db.QueryRow(`SELECT seen FROM `+t.receipts+` WHERE request_id=? AND `+t.owner+`=? AND epoch=?`, id, c.destination, c.AvailabilityEpoch).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}
	seen := []Unit{}
	return err == nil && json.Unmarshal([]byte(raw), &seen) == nil && len(seen) == 0
}

// recordAvailability commits new receipts and batches together. An initial
// hold leaves the owed units unrecorded so a later observation can batch them.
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
	holdInitial := held && len(seen) == 0 && id > c.AvailabilityFloor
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
		if owed && holdInitial {
			continue
		}
		seen = append(seen, unit)
		keys[unit.Key] = true
		added = true
		if owed {
			novel = append(novel, unit)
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

// availabilityGroup prefixes the event keys of one title's posts under the
// destination's current activation.
func availabilityGroup(c configuration, subject Subject) string {
	identity := fmt.Sprintf("%s:%s:%d:%s", subject.InstanceID, subject.MediaType, subject.TmdbID, subject.ForeignID)
	return fmt.Sprintf("available:%d:%x:", c.AvailabilityEpoch, sha256.Sum256([]byte(identity)))
}

func (s *Service) batchAvailability(tx *sql.Tx, c configuration, subject Subject, part availabilityPart) error {
	now := s.now().Unix()
	window := int64(c.GroupingMinutes) * 60
	t := tables(c.destination)
	// The first arrival owns the destination's fixed window. Appending an
	// arrival never moves its deadline, including across process restarts.
	group := availabilityGroup(c, subject)
	var rowID int64
	var raw string
	err := tx.QueryRow(`SELECT id,payload FROM `+t.outbox+` WHERE event_key LIKE ? AND `+t.owner+`=? AND revision=? AND status='pending' AND attempts=0 AND created_at>? ORDER BY id DESC LIMIT 1`, group+"%", c.destination, c.Revision, now-window).Scan(&rowID, &raw)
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
	return s.insertEvent(tx, c, fmt.Sprintf("%s%d:%d", group, now, part.RequestID), a, now+window)
}
