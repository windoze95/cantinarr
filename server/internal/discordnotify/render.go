package discordnotify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
)

func webhookDestination(c configuration) string {
	u, _ := url.Parse(c.Webhook)
	if c.ThreadID != "" {
		q := u.Query()
		q.Set("thread_id", c.ThreadID)
		u.RawQuery = q.Encode()
	}
	return u.String()
}

type requestAudience map[int64]string // current recipient and requested book format

func (audience requestAudience) wants(format string) bool {
	for _, selected := range audience {
		if selected == "" || selected == "both" || selected == format {
			return true
		}
	}
	return false
}

func (s *Service) requestRecipients(ctx context.Context, a requestAlert, units []Unit) (requestAudience, error) {
	if s.source == nil {
		return nil, ErrDeferred
	}
	ids := map[int64]string{a.UserID: a.BookFormat}
	if a.MediaType == "book" {
		rows, err := s.db.Query(`SELECT user_id,book_format FROM book_request_waiters WHERE request_id=?`, a.Subject.RequestID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var format string
			if err = rows.Scan(&id, &format); err != nil {
				rows.Close()
				return nil, err
			}
			ids[id] = format
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	out := requestAudience{}
	for id, format := range ids {
		if id <= 0 {
			continue
		}
		if a.MediaType == "book" && len(units) > 0 {
			match := false
			for _, unit := range units {
				if format == "" || format == "both" || format == unit.Format {
					match = true
				}
			}
			if !match {
				continue
			}
		}
		allowed, err := s.source.DiscordAuthorize(ctx, id, a.Subject)
		if err != nil {
			return nil, err
		}
		if allowed {
			out[id] = format
		}
	}
	return out, nil
}

func sameMusicAlbum(a, b Subject) bool {
	return a.MediaType == "music" && b.MediaType == "music" &&
		a.InstanceID != "" && a.InstanceID == b.InstanceID &&
		a.ForeignID != "" && a.ForeignID == b.ForeignID
}

func (s *Service) musicPosterMatches(ctx context.Context, announced, saved, live Subject) bool {
	if !sameMusicAlbum(announced, live) {
		return false
	}
	if saved.ForeignID == "" {
		// Approval reconciliation can complete an already monitored catalog
		// request without setting request_log.foreign_id. Its exact catalog
		// match must agree with the completed dispatch and saved record.
		err := s.db.QueryRowContext(ctx, `
			SELECT d.canonical_foreign_id
			FROM request_log r JOIN request_dispatch d ON d.request_id=r.id AND d.format=''
			WHERE r.id=? AND r.instance_id=? AND r.media_type='music' AND COALESCE(r.foreign_id,'')=''
			  AND r.catalog_provider='musicbrainz' AND r.catalog_id=d.canonical_foreign_id
			  AND d.state='complete' AND d.book_record_id>0 AND r.book_record_id=d.book_record_id`,
			saved.RequestID, live.InstanceID).Scan(&saved.ForeignID)
		if err != nil {
			return false
		}
	}
	return sameMusicAlbum(saved, live)
}

func (s *Service) prepareMessage(ctx context.Context, a requestAlert, c configuration, external string) (map[string]any, error) {
	kind := eventKind(a)
	recipients := []int64{}
	poster, _ := s.source.(interface {
		DiscordPoster(context.Context, Subject, []Unit, []int64, string) string
	})
	wantPoster := poster != nil && (c.EmbedPoster || c.destination == destinationWebhook)
	var musicPoster string
	if kind == RequestAvailable {
		if s.source == nil {
			return nil, ErrDeferred
		}
		a.Units, a.Username = nil, ""
		announced := a.Subject
		musicPosterEligible := wantPoster && announced.MediaType == "music"
		type availableRequest struct {
			id       int64
			alert    requestAlert
			units    []Unit
			audience requestAudience
		}
		eligible := make([]availableRequest, 0, len(a.Parts))
		for _, part := range a.Parts {
			current, err := loadRequestAlert(s.db, part.RequestID)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, err
			}
			live, err := s.source.DiscordAvailability(ctx, part.RequestID, false)
			if errors.Is(err, ErrUnverifiable) {
				// A permanently unverifiable selection cannot recover on retry.
				continue
			}
			if err != nil {
				return nil, err
			}
			available := map[string]Unit{}
			for _, u := range live.Units {
				available[u.Key] = u
			}
			verified := []Unit{}
			for _, u := range part.Units {
				if latest, ok := available[u.Key]; ok {
					verified = append(verified, latest)
				}
			}
			if len(verified) == 0 {
				continue
			}
			saved := current.Subject
			current.Subject = live.Subject
			audience, err := s.requestRecipients(ctx, current, verified)
			if err != nil {
				return nil, err
			}
			if len(audience) == 0 {
				continue
			}
			// A completed native record can acquire a different release-group
			// ID. Only the still-authorized parts can prove the announced cover.
			musicPosterEligible = musicPosterEligible && s.musicPosterMatches(ctx, announced, saved, live.Subject)
			eligible = append(eligible, availableRequest{id: part.RequestID, alert: current, units: verified, audience: audience})
		}
		if musicPosterEligible && len(eligible) > 0 {
			requestIDs := make([]int64, 0, len(eligible))
			for _, part := range eligible {
				requestIDs = append(requestIDs, part.id)
			}
			last := eligible[len(eligible)-1]
			musicPoster = poster.DiscordPoster(ctx, last.alert.Subject, last.units, requestIDs, last.alert.BookFormat)
			// Even an empty poster can follow a slow provider read. Recheck
			// access before using any participant in the outgoing payload.
			for i := range eligible {
				part := &eligible[i]
				audience, err := s.requestRecipients(ctx, part.alert, part.units)
				if err != nil {
					return nil, err
				}
				part.audience = audience
			}
		}
		units := map[string]Unit{}
		for _, part := range eligible {
			current, audience := part.alert, part.audience
			if len(audience) == 0 {
				continue
			}
			live := current.Subject
			a.Subject, a.Title, a.MediaType, a.TvdbID = live, live.Title, live.MediaType, current.TvdbID
			if _, ok := audience[current.UserID]; ok && !slices.Contains(a.Requesters, current.Username) {
				a.Requesters = append(a.Requesters, current.Username)
			}
			if !slices.Contains(a.RequestIDs, part.id) {
				a.RequestIDs = append(a.RequestIDs, part.id)
			}
			recipients = slices.AppendSeq(recipients, maps.Keys(audience))
			for _, u := range part.units {
				if current.MediaType != "book" || audience.wants(u.Format) {
					units[u.Key] = u
				}
			}
		}
		if len(units) == 0 {
			return nil, nil
		}
		if c.destination == destinationTelegram {
			a.Username = strings.Join(a.Requesters, ", ")
		}
		for _, u := range units {
			a.Units = append(a.Units, u)
		}
		sort.Slice(a.Units, func(i, j int) bool { return a.Units[i].Label < a.Units[j].Label })
	} else if a.Subject.RequestID > 0 {
		current, err := loadRequestAlert(s.db, a.Subject.RequestID)
		if err == sql.ErrNoRows {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		// Retain the recorded event; refresh identity and audience only.
		current.Kind, current.ActorID = kind, a.ActorID
		current.MentionIDs, current.SuppressRole = a.MentionIDs, a.SuppressRole
		a = current
		if kind == RequestAutoApproved {
			a.ActorID = a.UserID
		}
		if !adminEvent(kind) {
			audience, err := s.requestRecipients(ctx, a, nil)
			if err != nil {
				return nil, err
			}
			if len(audience) == 0 {
				return nil, nil
			}
			recipients = slices.Collect(maps.Keys(audience))
			if _, ok := audience[a.UserID]; !ok {
				a.Username = ""
			}
			if a.MediaType == "book" {
				if !audience.wants("ebook") {
					a.BookFormat = "audiobook"
				} else if !audience.wants("audiobook") {
					a.BookFormat = "ebook"
				}
			}
		}
	} else if a.IssueID > 0 {
		var reporter int64
		var source string
		if err := s.db.QueryRow(`SELECT COALESCE(i.reporter_id,0),i.source,COALESCE(u.username,'') FROM issues i LEFT JOIN users u ON u.id=i.reporter_id WHERE i.id=?`, a.IssueID).Scan(&reporter, &source, &a.Username); err != nil {
			if err == sql.ErrNoRows {
				return nil, nil
			}
			return nil, err
		}
		if source != "user" {
			return nil, nil
		}
		if kind != IssueCreated && reporter > 0 {
			if s.source == nil {
				return nil, ErrDeferred
			}
			allowed, err := s.source.DiscordAuthorize(ctx, reporter, a.Subject)
			if err != nil {
				return nil, err
			}
			if allowed {
				recipients = append(recipients, reporter)
			} else {
				a.Username = ""
			}
		}
	}
	if adminEvent(kind) || strings.HasPrefix(kind, "issue_") {
		rows, err := s.db.Query(`SELECT id FROM users WHERE role='admin'`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			recipients = append(recipients, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	// Webhooks include the poster when available; the other destinations ask
	// for it. A book's cover comes from a format the post announces.
	if a.Subject.MediaType == "music" {
		a.Subject.PosterURL = musicPoster
	} else if wantPoster {
		a.Subject.PosterURL = poster.DiscordPoster(ctx, a.Subject, a.Units, a.RequestIDs, a.BookFormat)
	}
	switch c.destination {
	case destinationTelegram:
		return telegramMessage(a, external, c), nil
	case destinationWebhook:
		return webhookMessage(a, external), nil
	}
	ids := []string{}
	roles := []string{}
	if c.EnableMentions {
		var err error
		ids, err = s.userMentions(recipients, kind, a.ActorID)
		if err != nil {
			return nil, err
		}
		if a.MentionIDs != nil {
			allowed := map[string]bool{}
			for _, id := range a.MentionIDs {
				allowed[id] = true
			}
			filtered := []string{}
			for _, id := range ids {
				if allowed[id] {
					filtered = append(filtered, id)
				}
			}
			ids = filtered
		}
		if !a.SuppressRole && c.RoleID != "" && c.RoleEvents[kind] {
			roles = append(roles, c.RoleID)
		}
	}
	payload := renderEvent(a, external, c)
	mentions := []string{}
	for _, id := range ids {
		mentions = append(mentions, "<@"+id+">")
	}
	for _, id := range roles {
		mentions = append(mentions, "<@&"+id+">")
	}
	payload["content"] = strings.Join(mentions, " ")
	payload["allowed_mentions"] = map[string]any{"parse": []string{}, "users": ids, "roles": roles}
	return payload, nil
}

func renderEvent(a requestAlert, external string, c configuration) map[string]any {
	kind := eventKind(a)
	color := 0x9b59b6
	switch kind {
	case RequestPending:
		color = 0xf39c12
	case RequestAvailable, IssueResolved:
		color = 0x2ecc71
	case RequestDenied, RequestFailed, IssueCreated, IssueReopened:
		color = 0xe74c3c
	}
	fields := []map[string]any{}
	add := func(name, value string) {
		if value != "" {
			fields = append(fields, map[string]any{"name": name, "value": plainText(value, 1000), "inline": true})
		}
	}
	add("Type", mediaTypeLabels[a.MediaType])
	add("Requester", a.Username)
	add("Library", a.Subject.Library)
	if len(a.Units) > 0 {
		add("Available", unitLabels(a.Units))
	} else if a.BookFormat != "" {
		add("Format", bookFormatLabels[a.BookFormat])
	}
	if a.Subject.RequestID > 0 && len(a.Parts) <= 1 {
		add("Request", fmt.Sprintf("#%d", a.Subject.RequestID))
	}
	if a.IssueID > 0 {
		add("Report", fmt.Sprintf("#%d", a.IssueID))
	}
	embed := map[string]any{"title": eventTitles[kind], "description": plainText(a.Title, 1000), "color": color, "fields": fields}
	if link := eventLink(a, external); link != "" {
		embed["url"] = link
	}
	if c.EmbedPoster && publicImageURL(a.Subject.PosterURL) {
		embed["thumbnail"] = map[string]string{"url": a.Subject.PosterURL}
	}
	payload := map[string]any{"embeds": []any{embed}, "tts": false, "allowed_mentions": map[string]any{"parse": []string{}, "users": []string{}, "roles": []string{}}}
	return withAppearance(c, payload)
}

var mediaTypeLabels = map[string]string{"movie": "Movie", "tv": "TV show", "book": "Book", "music": "Music"}
var bookFormatLabels = map[string]string{"ebook": "eBook", "audiobook": "Audiobook", "both": "eBook and audiobook"}

// unitLabels names what a post announces. Episodes are summarized by season:
// a season the post holds whole is "Season 3", consecutive whole seasons are
// "Seasons 1–12", a season's first episode alone is "Season 16 premiere",
// and part of a season lists its episodes.
func unitLabels(units []Unit) string {
	labels := []string{}
	seasons := map[int][]Unit{}
	for _, unit := range units {
		if unit.Season > 0 && unit.Episode > 0 {
			seasons[unit.Season] = append(seasons[unit.Season], unit)
		} else {
			labels = append(labels, unit.Label)
		}
	}
	if len(seasons) == 0 {
		return strings.Join(labels, ", ")
	}
	summary := []string{}
	if len(labels) > 0 {
		summary = append(summary, strings.Join(labels, ", "))
	}
	numbers := slices.Sorted(maps.Keys(seasons))
	premiere := func(episodes []int) bool { return len(episodes) == 1 && episodes[0] == 1 }
	for i := 0; i < len(numbers); i++ {
		season := numbers[i]
		episodes, whole := seasonEpisodes(seasons[season])
		switch {
		case premiere(episodes):
			summary = append(summary, fmt.Sprintf("Season %d premiere", season))
		case whole:
			last := season
			for i+1 < len(numbers) && numbers[i+1] == last+1 {
				next, nextWhole := seasonEpisodes(seasons[numbers[i+1]])
				if !nextWhole || premiere(next) {
					break
				}
				last = numbers[i+1]
				i++
			}
			if last == season {
				summary = append(summary, fmt.Sprintf("Season %d", season))
			} else {
				summary = append(summary, fmt.Sprintf("Seasons %d–%d", season, last))
			}
		case len(episodes) == 1:
			summary = append(summary, fmt.Sprintf("Season %d: episode %d", season, episodes[0]))
		default:
			summary = append(summary, fmt.Sprintf("Season %d: episodes %s", season, numberRanges(episodes)))
		}
	}
	return strings.Join(summary, "; ")
}

// seasonEpisodes returns a post's episode numbers in order, and whether
// they cover the full season.
func seasonEpisodes(units []Unit) ([]int, bool) {
	numbers := []int{}
	size := 0
	for _, unit := range units {
		if !slices.Contains(numbers, unit.Episode) {
			numbers = append(numbers, unit.Episode)
		}
		size = max(size, unit.SeasonEpisodes)
	}
	slices.Sort(numbers)
	return numbers, size > 0 && len(numbers) >= size
}

// numberRanges writes sorted numbers with runs joined: 1, 2, 3, 5 is "1–3, 5".
func numberRanges(numbers []int) string {
	parts := []string{}
	for i := 0; i < len(numbers); {
		j := i
		for j+1 < len(numbers) && numbers[j+1] == numbers[j]+1 {
			j++
		}
		if j > i {
			parts = append(parts, fmt.Sprintf("%d–%d", numbers[i], numbers[j]))
		} else {
			parts = append(parts, strconv.Itoa(numbers[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

func withAppearance(c configuration, payload map[string]any) map[string]any {
	if c.Username != "" {
		payload["username"] = c.Username
	}
	if c.AvatarURL != "" {
		payload["avatar_url"] = c.AvatarURL
	}
	return payload
}

// eventLink targets the web app's hash routes (#/path?query): the server
// answers every other path with the app shell, which then opens the dashboard.
func eventLink(a requestAlert, external string) string {
	u, err := url.Parse(external)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	path := ""
	switch {
	case a.IssueID > 0:
		path = fmt.Sprintf("/issues/%d", a.IssueID)
	case eventKind(a) == RequestPending || eventKind(a) == RequestFailed:
		path = "/approvals"
	case (a.MediaType == "movie" || a.MediaType == "tv") && a.Subject.TmdbID > 0:
		path = "/detail/" + a.MediaType + "/" + strconv.Itoa(a.Subject.TmdbID)
	case a.MediaType == "book" && a.Subject.ForeignID != "":
		path = "/detail/book/" + url.PathEscape(a.Subject.ForeignID)
	case a.MediaType == "music" && a.Subject.ForeignID != "":
		path = "/detail/album/" + url.PathEscape(a.Subject.ForeignID)
	}
	if path == "" {
		return ""
	}
	q := url.Values{}
	if a.Subject.InstanceID != "" && a.IssueID == 0 && path != "/approvals" {
		q.Set("instance_id", a.Subject.InstanceID)
	}
	if a.MediaType == "book" && a.IssueID == 0 && path != "/approvals" {
		q.Set("source", "chaptarr")
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	// Built by hand: URL.String would escape the already-escaped ids again.
	return strings.TrimRight(u.String(), "/") + "/#" + path
}
