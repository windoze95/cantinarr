package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestFreshAccountHistoryColumnsAreInInitSQL(t *testing.T) {
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	if _, err := database.Exec(initSQL); err != nil {
		t.Fatal(err)
	}

	for _, column := range []struct {
		table, name, target, onDelete string
	}{
		{"request_log", "deleted_user_id", "deleted_users", "NO ACTION"},
		{"request_log", "deleted_approved_by", "deleted_users", "NO ACTION"},
		{"issues", "deleted_reporter_id", "deleted_users", "NO ACTION"},
		{"issue_messages", "deleted_author_id", "deleted_users", "NO ACTION"},
		{"agent_actions", "deleted_decided_by", "deleted_users", "NO ACTION"},
		{"agent_approval_rules", "deleted_created_by", "deleted_users", "NO ACTION"},
		{"agent_approval_rules", "rearmed_by", "users", "SET NULL"},
	} {
		t.Run(column.table+"."+column.name, func(t *testing.T) {
			var matches int
			err := database.QueryRow(`
				SELECT count(*) FROM pragma_table_xinfo(?) c, pragma_foreign_key_list(?) f
				WHERE c.name = ? AND c.type = 'INTEGER' AND c."notnull" = 0
					AND c.dflt_value IS NULL AND c.pk = 0 AND c.hidden = 0
					AND f."from" = c.name AND f."table" = ? AND f."to" = 'id'
					AND f.on_update = 'NO ACTION' AND f.on_delete = ?`,
				column.table, column.table, column.name, column.target, column.onDelete).Scan(&matches)
			if err != nil {
				t.Fatal(err)
			}
			if matches != 1 {
				t.Fatalf("initSQL has %d matching nullable INTEGER foreign keys, want 1", matches)
			}
		})
	}
}

func TestOpenCompletesPartialAccountHistoryMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "partial.db")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a stopped startup with some account-history rungs still absent.
	_, err = database.Exec(`
		ALTER TABLE request_log DROP COLUMN deleted_approved_by;
		ALTER TABLE agent_approval_rules DROP COLUMN rearmed_by;
		INSERT INTO users (id, username, password_hash) VALUES (10, 'live', '');
		INSERT INTO deleted_users (id, username) VALUES (20, 'history');
		INSERT INTO request_log (id, user_id, tmdb_id, media_type, title, deleted_user_id)
			VALUES (1, 10, 123, 'movie', 'fixture', 20);
		INSERT INTO agent_approval_rules (id, problem_kind, action_kind, deleted_created_by)
			VALUES (1, 'fixture', 'rescan', 20);
		INSERT INTO deleted_book_request_waiters (request_id, user_id, book_format)
			VALUES (1, 20, 'ebook');`)
	closeErr := database.Close()
	if err != nil {
		t.Fatal(err)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}

	for attempt := range 2 {
		database, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Run([]string{"upgrade", "reopen"}[attempt], func(t *testing.T) {
			defer database.Close()
			assertAccountHistoryQuery(t, database, `PRAGMA foreign_keys`, 1)
			assertAccountHistoryQuery(t, database, `SELECT count(*) FROM pragma_foreign_key_check`, 0)
			assertAccountHistoryQuery(t, database, `
				SELECT count(*) FROM request_log r JOIN deleted_book_request_waiters w ON w.request_id = r.id
				WHERE r.id = 1 AND r.user_id = 10 AND r.deleted_user_id = 20
					AND r.deleted_approved_by IS NULL AND w.user_id = 20 AND w.book_format = 'ebook'`, 1)
			assertAccountHistoryQuery(t, database, `
				SELECT count(*) FROM agent_approval_rules WHERE id = 1 AND deleted_created_by = 20 AND rearmed_by IS NULL`, 1)
		})
	}
}

func assertAccountHistoryQuery(t *testing.T, database *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := database.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s = %d, want %d; error: %v", query, got, want, err)
	}
}
