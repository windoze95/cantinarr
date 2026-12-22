package discordnotify

import (
	"context"
	"path"
	"strings"
	"testing"
)

func TestMusicAvailabilityPosterPayloads(t *testing.T) {
	const album = "11111111-1111-4111-8111-111111111111"
	const other = "22222222-2222-4222-8222-222222222222"
	const cover = "https://coverartarchive.org/release-group/" + album + "/front-500"
	for _, tc := range []struct {
		name, kind, queuedID, savedID, liveID, liveInstance, poster string
		off, blocked, incomplete, filteredPart                      bool
		wantLookup, wantPoster                                      bool
	}{
		{name: "match", queuedID: album, savedID: album, liveID: album, poster: cover, wantLookup: true, wantPoster: true},
		{name: "blocked grouped part does not supply identity", queuedID: album, savedID: album, liveID: album, poster: cover, filteredPart: true, wantLookup: true, wantPoster: true},
		{name: "stale native ID now points at another album", queuedID: album, savedID: album, liveID: other, poster: cover},
		{name: "queued album differs", queuedID: other, savedID: album, liveID: album, poster: cover},
		{name: "saved album differs", queuedID: album, savedID: other, liveID: album, poster: cover},
		{name: "wrong library", queuedID: album, savedID: album, liveID: album, liveInstance: "sibling", poster: cover},
		{name: "missing cover", queuedID: album, savedID: album, liveID: album, wantLookup: true},
		{name: "invalid URL", queuedID: album, savedID: album, liveID: album, poster: "http://lidarr:8686/cover", wantLookup: true},
		{name: "posters off", queuedID: album, savedID: album, liveID: album, poster: cover, off: true},
		{name: "access revoked", queuedID: album, savedID: album, liveID: album, poster: cover, blocked: true},
		{name: "album no longer complete", queuedID: album, savedID: album, liveID: album, poster: cover, incomplete: true},
		{name: "approval", kind: RequestApproved, queuedID: album, savedID: album, liveID: album, poster: cover},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t)
			for _, instanceID := range []string{"music", "sibling"} {
				execSQL(t, s, `INSERT INTO service_instances(id,service_type,name,url,api_key) VALUES(?,'lidarr','Music','http://lidarr:8686','')`, instanceID)
			}
			id := seed(t, s, "music")
			execSQL(t, s, `UPDATE request_log SET foreign_id=?,instance_id='music',book_record_id=7 WHERE id=?`, tc.savedID, id)
			queued := Subject{RequestID: id, MediaType: "music", ForeignID: tc.queuedID, InstanceID: "music", Title: "A title"}
			live := queued
			live.ForeignID = tc.liveID
			if tc.liveInstance != "" {
				live.InstanceID = tc.liveInstance
			}
			units := []Unit{{Key: "album", Label: "Album ready"}}
			liveUnits := units
			if tc.incomplete {
				liveUnits = nil
			}
			source := &posterSource{poster: tc.poster, fakeSource: fakeSource{
				views:   map[int64]Availability{id: {Subject: live, Units: liveUnits}},
				blocked: map[int64]bool{1: tc.blocked},
			}}
			s.SetSource(source)
			alert := requestAlert{Kind: RequestAvailable, Subject: queued, Parts: []availabilityPart{{RequestID: id, Units: units}}}
			if tc.filteredPart {
				execSQL(t, s, `INSERT INTO users(id,username,password_hash) VALUES(2,'blocked','')`)
				blockedID := seed(t, s, "music")
				execSQL(t, s, `UPDATE request_log SET user_id=2,foreign_id=?,instance_id='music' WHERE id=?`, other, blockedID)
				mismatch := live
				mismatch.RequestID, mismatch.ForeignID = blockedID, other
				source.views[blockedID] = Availability{Subject: mismatch, Units: units}
				source.blocked[2] = true
				alert.Parts = append(alert.Parts, availabilityPart{RequestID: blockedID, Units: units})
			}
			if tc.kind != "" {
				alert.Kind, alert.Parts = tc.kind, nil
			}
			options := Options{EmbedPoster: !tc.off}
			discord, err := s.prepareMessage(context.Background(), alert, configuration{Options: options}, "")
			if err != nil {
				t.Fatal(err)
			}
			telegram, err := s.prepareMessage(context.Background(), alert, configuration{Options: options, destination: destinationTelegram}, "")
			if err != nil {
				t.Fatal(err)
			}
			if got := len(source.asked); (tc.wantLookup && got != 2) || (!tc.wantLookup && got != 0) {
				t.Errorf("poster lookups: %d (want lookup on both: %t)", got, tc.wantLookup)
			}
			if tc.blocked || tc.incomplete {
				if discord != nil || telegram != nil {
					t.Fatalf("ineligible event produced Discord %v or Telegram %v", discord, telegram)
				}
				return
			}
			embed := discord["embeds"].([]any)[0].(map[string]any)
			if embed["description"] != "A title" {
				t.Fatalf("missing Discord title: %v", embed)
			}
			if tc.wantPoster {
				if thumbnail, ok := embed["thumbnail"].(map[string]string); !ok || thumbnail["url"] != cover {
					t.Errorf("Discord thumbnail: %v", embed["thumbnail"])
				}
			} else if embed["thumbnail"] != nil {
				t.Errorf("unexpected Discord thumbnail: %v", embed["thumbnail"])
			}
			calls := telegramCapture(s)
			c := configuration{BotToken: testBotToken, ChatID: testChat}
			if result := sendTelegram(context.Background(), s.client, c, telegram); result.Status != "sent" || len(*calls) != 1 {
				t.Fatalf("Telegram send: %+v, calls: %d", result, len(*calls))
			}
			call := (*calls)[0]
			method := path.Base(call.method)
			if tc.wantPoster {
				caption, _ := call.body["caption"].(string)
				if method != "sendPhoto" || call.body["photo"] != cover || !strings.Contains(caption, "Album ready") {
					t.Errorf("Telegram %s photo: %v", method, call.body["photo"])
				}
			} else if text, _ := call.body["text"].(string); method != "sendMessage" || call.body["photo"] != nil || !strings.Contains(text, "A title") {
				t.Errorf("Telegram %s text: %q", method, text)
			}
			webhook, err := s.prepareMessage(context.Background(), alert, configuration{destination: destinationWebhook}, "")
			if err != nil {
				t.Fatal(err)
			}
			wantWebhookPoster := tc.wantPoster || tc.off
			if poster := webhook["data"].(map[string]any)["poster_url"]; (wantWebhookPoster && poster != cover) || (!wantWebhookPoster && poster != nil) {
				t.Errorf("webhook poster: %v (want poster: %t)", poster, wantWebhookPoster)
			}
		})
	}
}
