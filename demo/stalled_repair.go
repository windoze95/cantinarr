package main

import (
	"slices"
	"time"
)

const issStalledQueueID = 4211

// issRepairStalledDownload applies the seeded approval to the linked fake
// Radarr queue and, for a replacement search, writes grab and import receipts.
func issRepairStalledDownload(params map[string]any, now time.Time) (string, bool) {
	id, _ := issPInt(params, "queue_id")
	action, _ := params["action"].(string)
	if id != issStalledQueueID || params["media_type"] != mediaTypeMovie ||
		!slices.Contains([]string{"remove", "blocklist_only", "blocklist_search"}, action) {
		return "", false
	}
	arrEnsureSeeded()
	arrMu.Lock()
	defer arrMu.Unlock()
	movie := arrRequestMovieLocked(19, instRadarr)
	if movie == nil {
		return "", false
	}
	index := slices.IndexFunc(arrRQueue, func(row *arrQueueItem) bool {
		return row.ID == id && row.MovieID == movie.ID
	})
	if index < 0 {
		return "", false
	}
	arrRQueue = slices.Delete(arrRQueue, index, index+1)
	switch action {
	case "remove":
		return "Removed the simulated stalled release. The existing library copy is unchanged.", true
	case "blocklist_only":
		return "Removed the simulated stalled release without starting a replacement. The existing library copy is unchanged.", true
	}
	const title = "Metropolis.1927.1080p.BluRay.x265.RESTORED-DEMO"
	const quality = "Bluray-1080p"
	const download = "demo-metropolis-replacement"
	arrRHistory = append(arrRHistory,
		arrNewHistory(&arrHistoryRec{MovieID: movie.ID, DownloadID: download, SourceTitle: title, QualityName: quality, EventType: "grabbed", Date: now}),
		arrNewHistory(&arrHistoryRec{MovieID: movie.ID, DownloadID: download, SourceTitle: title, QualityName: quality, EventType: "downloadFolderImported", Date: now.Add(time.Millisecond)}),
	)
	movie.HasFile, movie.IsAvailable, movie.CutoffNotMet = true, true, false
	movie.QualityName, movie.FileDate = quality, now
	return "The stalled release was removed. The simulated replacement appears in Radarr's grab and import history.", true
}
