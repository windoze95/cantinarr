package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	arrSReviewedIssue    = 7
	arrSReviewedDownload = "SABnzbd_nzo_demo_reviewed"
	arrSReviewedShow     = 90002
	arrSWaitingDownload  = "SABnzbd_nzo_demo02"
)

var arrSReviewedEpisodes = [...]int{90002104, 90002113}

// Protected by arrMu.
var (
	arrSNextFileID = 200_000_000
	arrSCommands   = []arrSCommandRecord{}
)

type arrSCommandRecord struct {
	instanceID string
	body       map[string]any
}

func arrSRecordCommand(instanceID, name string) map[string]any {
	arrMu.Lock()
	defer arrMu.Unlock()
	body := map[string]any{
		"id": len(arrSCommands) + 1, "name": name, "commandName": name,
		"status": "completed", "queued": arrISO(time.Now().UTC()), "trigger": "manual",
	}
	arrSCommands = append(arrSCommands, arrSCommandRecord{instanceID: instanceID, body: body})
	return body
}

func arrSGetCommand(w http.ResponseWriter, instanceID, rawID string) {
	id, _ := strconv.Atoi(rawID)
	arrMu.Lock()
	defer arrMu.Unlock()
	if id <= 0 || id > len(arrSCommands) || arrSCommands[id-1].instanceID != instanceID {
		writeErr(w, http.StatusNotFound, "command not found")
		return
	}
	writeJSON(w, http.StatusOK, arrSCommands[id-1].body)
}

func arrSFileID(episodeID int, f *arrEpisodeFile) int {
	if f.ID != 0 {
		return f.ID
	}
	return arrEpisodeFileID(episodeID)
}

func arrSImportName(q *arrQueueItem) string {
	if q.DownloadID == arrSReviewedDownload {
		return fmt.Sprintf("%s-%d.mkv", q.Title, q.EpisodeID)
	}
	return q.Title + ".mkv"
}

func arrSImportPath(q *arrQueueItem) string {
	return q.OutputPath + "/" + arrSImportName(q)
}

func arrSImportable(q *arrQueueItem) bool {
	return q.Status == "completed" && (q.TrackedDownloadState == "importBlocked" || q.TrackedDownloadState == "importPending")
}

type arrSImportFile struct {
	Path       string `json:"path"`
	SeriesID   int    `json:"seriesId"`
	EpisodeIDs []int  `json:"episodeIds"`
	DownloadID string `json:"downloadId"`
}

func arrSApplyManualImport(files []arrSImportFile, mode, instanceID string) bool {
	if len(files) == 0 {
		return false
	}
	arrMu.Lock()
	seen := map[int]bool{}
	selected := make([]*arrQueueItem, 0, len(files))
	for _, file := range files {
		var item *arrQueueItem
		if len(file.EpisodeIDs) == 1 && file.DownloadID != "" && !seen[file.EpisodeIDs[0]] {
			for _, q := range arrSQueue {
				if q.SeriesID != file.SeriesID || q.EpisodeID != file.EpisodeIDs[0] ||
					q.DownloadID != file.DownloadID || arrSImportPath(q) != file.Path || !arrSImportable(q) {
					continue
				}
				st, _, _, _, ok := arrSFindEpisodeLocked(q.EpisodeID, instanceID)
				if ok && st.ID == q.SeriesID &&
					(mode == "auto" || mode == "copy" && q.Protocol == "torrent" || mode == "move" && q.Protocol == "usenet") {
					item = q
					break
				}
			}
		}
		if item == nil {
			arrMu.Unlock()
			return false
		}
		seen[item.EpisodeID] = true
		selected = append(selected, item)
	}
	reviewed, waiting := false, false
	for _, item := range selected {
		arrSImportEpisodeLocked(item, instanceID)
		reviewed = reviewed || item.DownloadID == arrSReviewedDownload
		waiting = waiting || item.DownloadID == arrSWaitingDownload
	}
	verified := 0
	if reviewed {
		for _, episodeID := range arrSReviewedEpisodes {
			st, _, _, _, ok := arrSFindEpisodeLocked(episodeID, instanceID)
			if !ok || st.Files[episodeID] == nil {
				continue
			}
			fileID := strconv.Itoa(arrSFileID(episodeID, st.Files[episodeID]))
			for _, row := range arrSHistory {
				if row.SeriesID == st.ID && row.EpisodeID == episodeID && row.DownloadID == arrSReviewedDownload &&
					row.EventType == "downloadFolderImported" && row.Data["fileId"] == fileID {
					verified++
					break
				}
			}
		}
	}
	arrMu.Unlock()
	if reviewed {
		arrSUpdateReviewedIssue(verified)
	}
	if waiting {
		arrSResolveWaitingImport()
	}
	return true
}

func arrSSeedReviewedImport(now time.Time) {
	st := arrSSeriesByTmdb[arrSReviewedShow]
	title := "Classic.Science.Theater.S01.Review.Pack-DEMO"
	for _, episodeID := range arrSReviewedEpisodes {
		arrSQueue = append(arrSQueue, &arrQueueItem{
			ID: arrSNextQueueID, SeriesID: st.ID, EpisodeID: episodeID, SeasonNumber: 1,
			Title: title, Status: "completed", TrackedDownloadStatus: "warning",
			TrackedDownloadState: "importBlocked", Protocol: "usenet",
			Indexer: "DemoNZB", DownloadClient: "SABnzbd", Size: 900_000_000,
			DownloadID: arrSReviewedDownload, OutputPath: "/downloads/complete/" + title,
			QualityName: "WEBDL-1080p", Added: now.Add(-3 * time.Hour),
			StatusMessages: []arrStatusMessage{{
				Title: title, Messages: []string{"Individual episode mappings need review before importing."},
			}},
		})
		arrSNextQueueID++
	}
}

func arrSQueueRelease(instanceID string, seriesID, seasonNumber, episodeID, release int) (valid, changed bool) {
	arrMu.Lock()
	defer arrMu.Unlock()
	st := arrSSeriesByIDLocked(seriesID)
	if st == nil || st.InstanceID != instanceID {
		return false, false
	}
	show, ok := findShow(st.TmdbID)
	if !ok {
		return false, false
	}
	qualities := [...]string{"Bluray-1080p", "WEBDL-1080p", "WEBDL-720p", "HDTV-720p"}
	quality := qualities[release-1]
	protocol, indexer, client := "usenet", "DemoNZB", "SABnzbd"
	if release == 1 || release == 4 {
		protocol, indexer, client = "torrent", "DemoTorrents", "qBittorrent"
	}
	downloadID := fmt.Sprintf("demo-manual-%d", arrSNextQueueID)
	now := time.Now().UTC()
	for _, season := range show.Seasons {
		native := arrSNativeSeasonNumber(st, season.SeasonNumber)
		if episodeID == 0 && native != seasonNumber {
			continue
		}
		for _, ep := range season.Episodes {
			if episodeID != 0 && ep.ID != episodeID {
				continue
			}
			valid = true
			air, aired := arrDate(ep.AirDate)
			if !aired || air.After(now) || episodeID == 0 && st.Files[ep.ID] != nil ||
				slices.ContainsFunc(arrSQueue, func(row *arrQueueItem) bool {
					return row.SeriesID == st.ID && row.EpisodeID == ep.ID
				}) {
				continue
			}
			title := fmt.Sprintf("%s.S%02dE%02d.%s.x264-DEMO", arrDotted(show.Name), native, ep.EpisodeNumber, quality)
			arrSQueue = append(arrSQueue, &arrQueueItem{
				ID: arrSNextQueueID, SeriesID: st.ID, EpisodeID: ep.ID, SeasonNumber: native,
				Title: title, Status: "completed", TrackedDownloadStatus: "ok", TrackedDownloadState: "importPending",
				Protocol: protocol, Indexer: indexer, DownloadClient: client, DownloadID: downloadID,
				OutputPath: "/downloads/complete/" + downloadID, Size: arrEpisodeSize(ep.Runtime, quality),
				QualityName: quality, Added: now,
			})
			arrSNextQueueID++
			arrSHistory = append(arrSHistory, arrNewHistory(&arrHistoryRec{
				SeriesID: st.ID, EpisodeID: ep.ID, DownloadID: downloadID, SourceTitle: title,
				EventType: "grabbed", QualityName: quality, Date: now,
				Data: map[string]string{"indexer": indexer, "downloadClient": client},
			}))
			changed = true
		}
	}
	return valid, changed
}

func arrSResolveWaitingImport() {
	const issueID = 3
	issMu.Lock()
	issue := issIssues[issueID]
	if issue.ClosedAt != nil {
		issMu.Unlock()
		return
	}
	now := time.Now().UTC()
	issue.Status, issue.ResolutionKind = "resolved", "arr_state_cleared"
	issue.UpdatedAt, issue.ClosedAt = now, &now
	issue.Read = issSettings.MarkResolvedAsRead
	issue.Resolution = "The simulated import pass added the episode file and recorded the import in Sonarr history."
	issLockedAppendMsg(issueID, "system", "", issue.Resolution, now)
	issMu.Unlock()
	wsToAdmins(evtIssueUpdated, map[string]any{"issue_id": issueID})
}

func arrSUpdateReviewedIssue(verified int) {
	issMu.Lock()
	issue := issIssues[arrSReviewedIssue]
	if issue.ClosedAt != nil {
		issMu.Unlock()
		return
	}
	now := time.Now().UTC()
	message := fmt.Sprintf("Simulated import verified for %d of %d affected episodes from matching Sonarr files and import history.", verified, len(arrSReviewedEpisodes))
	issue.UpdatedAt = now
	issue.Resolution = message
	if verified == len(arrSReviewedEpisodes) {
		issue.Status, issue.ResolutionKind, issue.ClosedAt = "resolved", "arr_state_cleared", &now
		issue.Read = issSettings.MarkResolvedAsRead
	} else {
		message += " Review the remaining episode in Import Doctor."
	}
	issLockedAppendMsg(issue.ID, "system", "", message, now)
	issMu.Unlock()
	wsToAdmins(evtIssueUpdated, map[string]any{"issue_id": arrSReviewedIssue})
}
