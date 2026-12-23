package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenUpgradesOldestShippedSchema proves the in-code ALTER ladder end to
// end: a database created by the oldest representative shipped schema (see
// testdata/oldest_schema.sql for why that snapshot) opens with today's code,
// keeps every seeded row and value, gains the new columns and tables, and a
// second Open is a harmless no-op.
func TestOpenUpgradesOldestShippedSchema(t *testing.T) {
	// backfillLegacyPersonalCodex consults these; pin them so a developer's
	// shell exports cannot change what the ladder does.
	t.Setenv("CANTINARR_AI_PROVIDER", "")
	t.Setenv("CANTINARR_AI_MODEL", "")

	schema, err := os.ReadFile(filepath.Join("testdata", "oldest_schema.sql"))
	if err != nil {
		t.Fatalf("read oldest schema fixture: %v", err)
	}

	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("create legacy database: %v", err)
	}
	if _, err := legacy.Exec(string(schema)); err != nil {
		legacy.Close()
		t.Fatalf("apply legacy schema: %v", err)
	}
	// Seed rows exactly as the old schema allowed — no columns that did not
	// exist yet. The api key is a fake test value, not a credential.
	if _, err := legacy.Exec(`
		INSERT INTO users (id, username, password_hash, role) VALUES (1, 'admin', 'legacy-admin-hash', 'admin');
		INSERT INTO users (id, username, password_hash, role) VALUES (2, 'requester', '', 'user');
		INSERT INTO service_instances (id, service_type, name, url, api_key, is_default, sort_order)
			VALUES ('radarr-main', 'radarr', 'Radarr', 'http://radarr.local:7878', 'fake-legacy-api-key', 1, 0);
		INSERT INTO service_instances (id, service_type, name, url, api_key, is_default, sort_order)
			VALUES ('sonarr-main', 'sonarr', 'Sonarr', 'http://sonarr.local:8989', 'fake-sonarr-key', 0, 0);
		INSERT INTO service_instances (id, service_type, name, url, api_key, is_default, sort_order)
			VALUES ('chaptarr-main', 'chaptarr', 'Chaptarr', 'http://chaptarr.local:8787', 'fake-chaptarr-key', 0, 0);
		INSERT INTO service_instances (id, service_type, name, url, api_key, is_default, sort_order)
			VALUES ('sab-main', 'sabnzbd', 'SABnzbd', 'http://sab.local:8080', 'fake-sab-key', 0, 0);
		INSERT INTO request_log (id, user_id, tmdb_id, media_type, title, status)
			VALUES (1, 2, 603, 'movie', 'The Matrix', 'requested');
		INSERT INTO settings (key, value) VALUES ('request_settings', '{"require_approval":true}');
		INSERT INTO devices (id, user_id, device_name) VALUES ('device-1', 2, 'Legacy iPhone');`,
	); err != nil {
		legacy.Close()
		t.Fatalf("seed legacy rows: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy database: %v", err)
	}

	// First Open climbs the whole ladder; the second proves it is idempotent
	// on an already-upgraded database. Save profile settings between opens
	// so a rerun that clobbers them fails the assertions below.
	upgraded, err := Open(path)
	if err != nil {
		t.Fatalf("Open legacy database: %v", err)
	}
	var moviePinned, tvPinned bool
	if err := upgraded.QueryRow(`SELECT movie_profile_pinned, tv_profile_pinned FROM request_log WHERE id = 1`).Scan(&moviePinned, &tvPinned); err != nil || moviePinned || tvPinned {
		upgraded.Close()
		t.Fatalf("legacy request pins = (movie %t, TV %t), want both false; error=%v", moviePinned, tvPinned, err)
	}
	var snapshots int
	if err := upgraded.QueryRow(`SELECT count(*) FROM request_destinations`).Scan(&snapshots); err != nil || snapshots != 0 {
		upgraded.Close()
		t.Fatalf("upgrade invented request destinations: %d (%v)", snapshots, err)
	}
	if _, err := upgraded.Exec(`
		UPDATE request_log SET movie_profile_pinned = 1, tv_profile_pinned = 1 WHERE id = 1;
		INSERT INTO user_radarr_request_profiles (user_id, instance_id, profile_ids) VALUES (2, 'radarr-main', '[3]');
		INSERT INTO user_sonarr_request_profiles (user_id, instance_id, profile_ids) VALUES (2, 'sonarr-main', '[5]');
		UPDATE service_instances SET destination_generation=2 WHERE id='radarr-main';
		INSERT INTO instance_request_destinations VALUES ('radarr-main',2,'{"id":3,"path":"/movies"}');
		INSERT INTO user_request_destinations VALUES (2,'radarr-main',2,'restricted',0,'[{"id":3,"path":"/movies"}]',1);
		INSERT INTO request_destinations VALUES (1,'{"instance_id":"radarr-main","generation":2,"native_id":27}');`,
	); err != nil {
		upgraded.Close()
		t.Fatalf("save upgraded request profile settings: %v", err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatalf("close after first upgrade: %v", err)
	}
	database, err := Open(path)
	if err != nil {
		t.Fatalf("re-Open upgraded database: %v", err)
	}
	defer database.Close()
	var taggedInstances, tagJobs int
	if err := database.QueryRow(`SELECT COUNT(*) FROM service_instances WHERE tag_requests!=0`).Scan(&taggedInstances); err != nil || taggedInstances != 0 {
		t.Fatalf("legacy instances enabled requester tags: count=%d error=%v", taggedInstances, err)
	}
	if err := database.QueryRow(`SELECT COUNT(*) FROM request_tag_jobs`).Scan(&tagJobs); err != nil || tagJobs != 0 {
		t.Fatalf("upgrade backfilled requester tag jobs: count=%d error=%v", tagJobs, err)
	}

	// Users survive with their values, and the one-time backfills applied:
	// password/passkey stay enabled for admins, shared AI access is
	// grandfathered for everyone who predates the grant column.
	for _, want := range []struct {
		username        string
		passwordHash    string
		role            string
		passwordEnabled bool
		passkeyEnabled  bool
	}{
		{username: "admin", passwordHash: "legacy-admin-hash", role: "admin", passwordEnabled: true, passkeyEnabled: true},
		{username: "requester", passwordHash: "", role: "user", passwordEnabled: false, passkeyEnabled: false},
	} {
		var passwordHash, role string
		var passwordEnabled, passkeyEnabled, aiShared bool
		if err := database.QueryRow(
			`SELECT password_hash, role, password_enabled, passkey_enabled, ai_shared_enabled FROM users WHERE username = ?`,
			want.username,
		).Scan(&passwordHash, &role, &passwordEnabled, &passkeyEnabled, &aiShared); err != nil {
			t.Fatalf("read upgraded user %q: %v", want.username, err)
		}
		if passwordHash != want.passwordHash || role != want.role {
			t.Fatalf("user %q = (%q, %q), want (%q, %q)", want.username, passwordHash, role, want.passwordHash, want.role)
		}
		if passwordEnabled != want.passwordEnabled || passkeyEnabled != want.passkeyEnabled {
			t.Fatalf("user %q gates = (password %t, passkey %t), want (%t, %t)",
				want.username, passwordEnabled, passkeyEnabled, want.passwordEnabled, want.passkeyEnabled)
		}
		if !aiShared {
			t.Fatalf("user %q lost the grandfathered shared AI grant", want.username)
		}
	}

	// The instance keeps its api key and default flag; the columns added by
	// the ladder exist and carry their defaults.
	var apiKey, instanceURL, instanceUsername, webhookToken, mediaDownloadMode, mediaPathMappings, mediaServerConfig string
	var isDefault bool
	if err := database.QueryRow(
		`SELECT api_key, url, username, webhook_token, is_default, media_download_mode, media_path_mappings, media_server_config FROM service_instances WHERE id = 'radarr-main'`,
	).Scan(&apiKey, &instanceURL, &instanceUsername, &webhookToken, &isDefault, &mediaDownloadMode, &mediaPathMappings, &mediaServerConfig); err != nil {
		t.Fatalf("read upgraded service instance: %v", err)
	}
	if mediaServerConfig != "{}" {
		t.Fatalf("media_server_config = %q after upgrade, want {}", mediaServerConfig)
	}
	if apiKey != "fake-legacy-api-key" || instanceURL != "http://radarr.local:7878" || !isDefault {
		t.Fatalf("service instance = (%q, %q, default %t), want seeded values intact", apiKey, instanceURL, isDefault)
	}
	if instanceUsername != "" || webhookToken != "" {
		t.Fatalf("new instance columns = (username %q, webhook_token %q), want empty defaults", instanceUsername, webhookToken)
	}
	if mediaDownloadMode != "identity" || mediaPathMappings != "[]" {
		t.Fatalf("legacy media config = (mode %q, mappings %q), want identity/[]", mediaDownloadMode, mediaPathMappings)
	}
	for _, want := range []struct {
		id   string
		mode string
	}{
		{id: "sonarr-main", mode: "identity"},
		{id: "chaptarr-main", mode: "identity"},
		{id: "sab-main", mode: "disabled"},
	} {
		var mode, mappings string
		if err := database.QueryRow(
			`SELECT media_download_mode, media_path_mappings FROM service_instances WHERE id = ?`,
			want.id,
		).Scan(&mode, &mappings); err != nil {
			t.Fatalf("read upgraded media config for %s: %v", want.id, err)
		}
		if mode != want.mode || mappings != "[]" {
			t.Errorf("%s media config = (mode %q, mappings %q), want %s/[]", want.id, mode, mappings, want.mode)
		}
	}

	// The request row survives; the approval-era columns exist and are NULL.
	var tmdbID int
	var title, status string
	var tvdbID, approvedBy sql.NullInt64
	var foreignID sql.NullString
	if err := database.QueryRow(
		`SELECT tmdb_id, title, status, tvdb_id, foreign_id, approved_by FROM request_log WHERE id = 1`,
	).Scan(&tmdbID, &title, &status, &tvdbID, &foreignID, &approvedBy); err != nil {
		t.Fatalf("read upgraded request: %v", err)
	}
	if tmdbID != 603 || title != "The Matrix" || status != "requested" {
		t.Fatalf("request = (%d, %q, %q), want (603, \"The Matrix\", \"requested\")", tmdbID, title, status)
	}
	if tvdbID.Valid || foreignID.Valid || approvedBy.Valid {
		t.Fatalf("new request columns = (tvdb %v, foreign %v, approved_by %v), want all NULL", tvdbID, foreignID, approvedBy)
	}
	if err := database.QueryRow(`SELECT movie_profile_pinned, tv_profile_pinned FROM request_log WHERE id = 1`).Scan(&moviePinned, &tvPinned); err != nil || !moviePinned || !tvPinned {
		t.Fatalf("reopened request pins = (movie %t, TV %t), want both true; error=%v", moviePinned, tvPinned, err)
	}
	var generation int
	var scope, root, snapshot string
	var choose bool
	if err := database.QueryRow(`SELECT i.destination_generation,p.destination_scope,p.allow_choice,d.root,r.snapshot
		FROM service_instances i JOIN instance_request_destinations d ON d.instance_id=i.id
		JOIN user_request_destinations p ON p.instance_id=i.id CROSS JOIN request_destinations r
		WHERE i.id='radarr-main' AND p.user_id=2 AND r.request_id=1`).Scan(&generation, &scope, &choose, &root, &snapshot); err != nil ||
		generation != 2 || scope != "restricted" || choose || root != `{"id":3,"path":"/movies"}` || snapshot != `{"instance_id":"radarr-main","generation":2,"native_id":27}` {
		t.Fatalf("reopened destination data: %d %q %t %s %s (%v)", generation, scope, choose, root, snapshot, err)
	}
	for _, policy := range []struct{ table, instance, profiles string }{
		{"user_radarr_request_profiles", "radarr-main", "[3]"},
		{"user_sonarr_request_profiles", "sonarr-main", "[5]"},
	} {
		var profiles string
		if err := database.QueryRow(`SELECT profile_ids FROM `+policy.table+` WHERE user_id = 2 AND instance_id = ?`, policy.instance).Scan(&profiles); err != nil || profiles != policy.profiles {
			t.Fatalf("reopened %s profiles = %q, want %q; error=%v", policy.table, profiles, policy.profiles, err)
		}
	}

	var settingValue string
	if err := database.QueryRow(`SELECT value FROM settings WHERE key = 'request_settings'`).Scan(&settingValue); err != nil {
		t.Fatalf("read upgraded setting: %v", err)
	}
	if settingValue != `{"require_approval":true}` {
		t.Fatalf("setting value = %q, want seeded JSON intact", settingValue)
	}

	var deviceName, hardwareID string
	if err := database.QueryRow(`SELECT device_name, hardware_id FROM devices WHERE id = 'device-1'`).Scan(&deviceName, &hardwareID); err != nil {
		t.Fatalf("read upgraded device: %v", err)
	}
	if deviceName != "Legacy iPhone" || hardwareID != "" {
		t.Fatalf("device = (%q, hardware %q), want (\"Legacy iPhone\", \"\")", deviceName, hardwareID)
	}

	// Existing rows survive both upgrade passes; settings also records the
	// assignment migration and that this installation has been configured.
	for table, want := range map[string]int{"users": 2, "service_instances": 4, "request_log": 1, "settings": 3, "devices": 1} {
		var count int
		if err := database.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != want {
			t.Fatalf("%s row count = %d after upgrade, want %d", table, count, want)
		}
	}
	for _, key := range []string{"instance_assignments_v1", "instance_setup_started"} {
		var value string
		if err := database.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&value); err != nil || value != "true" {
			t.Fatalf("upgrade marker %s=%q, error=%v", key, value, err)
		}
	}

	// Spot-check tables that did not exist in the old schema: created by
	// today's initSQL and empty.
	for _, table := range []string{"issues", "notification_prefs", "user_default_instances", "webauthn_credentials", "user_ai_settings", "arr_queue_witness", "content_alert_claims", "user_media_server_accounts", "user_content_policies", "apple_tv_devices", "apple_tv_grants"} {
		var count int
		if err := database.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatalf("new table %s missing after upgrade: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("new table %s has %d unexpected rows", table, count)
		}
	}
}
