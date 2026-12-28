package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestAIActionProposalUpgradeKeepsExistingProfileHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-proposals.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema := initSQL
	for _, column := range []string{
		"origin TEXT NOT NULL DEFAULT 'external_mcp',",
		"requires_shared_ai INTEGER NOT NULL DEFAULT 0,",
		"action_kind TEXT NOT NULL DEFAULT '',",
		"action_input TEXT NOT NULL DEFAULT '',",
	} {
		schema = strings.Replace(schema, "    "+column+"\n", "", 1)
	}
	if _, err := legacy.Exec(schema + `
		CREATE UNIQUE INDEX idx_profile_change_proposals_one_pending ON profile_change_proposals
		    (service_type, instance_id, profile_id) WHERE status='pending';
		INSERT INTO profile_change_proposals(service_type,instance_id,profile_id,plan_json,instance_binding,status,created_at,expires_at,result_text)
		    VALUES ('radarr','movies',1,'{}',X'00','pending','2026-07-01 12:00:00','2026-07-08 12:00:00',''),
		           ('radarr','movies',1,'{}',X'00','applied','2026-07-01 12:00:00','2026-07-08 12:00:00','Verified');`); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		database, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		var count int
		err = database.QueryRow(`SELECT COUNT(*) FROM profile_change_proposals
			WHERE origin='external_mcp' AND action_kind='' AND action_input='' AND requires_shared_ai=0 AND
		          ((status='pending' AND expires_at='2026-07-01 12:10:00') OR
		           (status='applied' AND expires_at='2026-07-08 12:00:00' AND result_text='Verified'))`).Scan(&count)
		if err != nil || count != 2 {
			t.Fatalf("migrated legacy rows = %d, %v", count, err)
		}
		if err := database.QueryRow(`SELECT COUNT(*) FROM sqlite_schema
			WHERE name='idx_profile_change_proposals_one_pending'`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("legacy single-profile index remains: %d, %v", count, err)
		}
		database.Close()
	}
}
