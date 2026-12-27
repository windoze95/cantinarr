package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/db"
	"modernc.org/sqlite"
)

func TestDeleteUserWithMovieHistory(t *testing.T) {
	database, err := db.Open(filepath.Join(t.TempDir(), "synthetic.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	conn, err := database.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var enforced int
	err = conn.QueryRowContext(context.Background(), `PRAGMA foreign_keys`).Scan(&enforced)
	conn.Close() // db.Open uses a single pooled connection, including for DELETE.
	if err != nil || enforced != 1 {
		t.Fatalf("foreign_keys = %d, %v", enforced, err)
	}
	svc := NewService(database, "synthetic-deletion-secret")
	if err = svc.EnsureAdmin("testpass123"); err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login("admin", "testpass123", "Synthetic admin", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO users(id,username,password_hash) VALUES(2,'oidc-reader',''),(3,'control','')`,
		`INSERT INTO oidc_identities(issuer,subject,user_id) VALUES('https://synthetic.invalid','reader',2)`,
		`INSERT INTO request_log(id,user_id,tmdb_id,media_type,title,status) VALUES(1,2,123,'movie','Synthetic movie','requested')`,
	} {
		if _, err = database.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	router := chi.NewRouter()
	router.With(svc.AuthMiddleware, RequirePermission(PermissionUsersManage)).
		Delete("/api/admin/users/{userID}", NewHandler(svc).HandleDeleteUser)
	del := func(id int) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/admin/users/"+strconv.Itoa(id), nil)
		req.Header.Set("Authorization", "Bearer "+login.AccessToken)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	if res := del(3); res.Code != http.StatusOK {
		t.Fatalf("normal control: DELETE = %d %s", res.Code, res.Body)
	}
	t.Log("normal control: DELETE 200; foreign_keys=1")
	if res := del(2); res.Code != http.StatusOK {
		cause := svc.DeleteUser(1, 2)
		var sqliteErr *sqlite.Error
		if errors.As(cause, &sqliteErr) && sqliteErr.Code() == 787 {
			t.Logf("service reproduced SQLITE_CONSTRAINT_FOREIGNKEY (787): %v", cause)
		}
		t.Fatalf("OIDC movie requester: DELETE = %d %s; want 200; service error: %v", res.Code, res.Body, cause)
	}
	var users, requests, violations int
	for query, result := range map[string]*int{
		`SELECT COUNT(*) FROM users WHERE id=2`:                                   &users,
		`SELECT COUNT(*) FROM request_log WHERE id=1 AND title='Synthetic movie'`: &requests,
		`SELECT COUNT(*) FROM pragma_foreign_key_check`:                           &violations,
	} {
		if err := database.QueryRow(query).Scan(result); err != nil {
			t.Fatal(err)
		}
	}
	if users != 0 || requests != 1 || violations != 0 {
		t.Fatalf("user=%d history=%d FK violations=%d", users, requests, violations)
	}
}

func TestUserDeletionSchemaDependencies(t *testing.T) {
	svc := setupTestService(t)
	rows, err := svc.db.Query(`SELECT s.name || '.' || f."from" FROM sqlite_schema s,
		pragma_foreign_key_list(s.name) f
		WHERE s.type='table' AND f."table"='users' AND f.on_delete='NO ACTION' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actual []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatal(err)
		}
		actual = append(actual, ref)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"agent_actions.decided_by", "agent_approval_rules.created_by", "connect_tokens.created_by",
		"connect_tokens.user_id", "devices.user_id", "issue_messages.author_id", "issues.reporter_id",
		"refresh_tokens.user_id", "request_log.approved_by", "request_log.user_id",
	}
	if !slices.Equal(actual, want) {
		t.Fatalf("review account deletion for changed non-cascading FKs: %v; want %v", actual, want)
	}
}

func TestDeleteUserConflictsRollbackAndRecovery(t *testing.T) {
	svc := setupTestService(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := svc.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, want int) {
		t.Helper()
		var got int
		if err := svc.db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d, %v; want %d", query, got, err, want)
		}
	}
	exec(`INSERT INTO users(id,username,password_hash,role) VALUES(2,'departing','','admin'),(3,'reader','','user')`)
	if err := svc.SetPassword(2, "testpass123"); err != nil {
		t.Fatal(err)
	}
	login, err := svc.Login("departing", "testpass123", "Synthetic target", "")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO oidc_identities(issuer,subject,user_id) VALUES('https://synthetic.invalid','target',2)`)
	exec(`INSERT INTO oauth_clients(client_id,client_name,redirect_uris,grant_types,response_types)
	      VALUES('fixture-client','Synthetic','[]','[]','[]')`)
	exec(`INSERT INTO oauth_authorization_codes(code_hash,client_id,user_id,redirect_uri,code_challenge,resource,scope,expires_at)
	      VALUES('fixture-code','fixture-client',2,'https://synthetic.invalid','fixture-challenge','fixture-resource','mcp','2099-01-01')`)
	exec(`INSERT INTO oauth_refresh_tokens(token_hash,client_id,user_id,device_id,resource,scope,expires_at)
	      SELECT 'fixture-refresh','fixture-client',2,id,'fixture-resource','mcp','2099-01-01' FROM devices WHERE user_id=2`)
	exec(`INSERT INTO connect_tokens(token,user_id,created_by,expires_at)
	      VALUES('target-invite',2,1,'2099-01-01'),('created-invite',3,2,'2099-01-01')`)
	exec(`INSERT INTO push_tokens(id,device_id,user_id,token) SELECT 'legacy',id,2,'not-a-real-token' FROM devices WHERE user_id=2`)
	exec(`INSERT INTO plex_identities(plex_account_id,user_id) VALUES(42,2)`)
	exec(`INSERT INTO service_instances(id,service_type,name,url,api_key) VALUES('books','chaptarr','Books','http://books.invalid','synthetic')`)
	exec(`INSERT INTO user_instance_grants(user_id,instance_id) VALUES(2,'books')`)
	exec(`INSERT INTO request_log(id,user_id,approved_by,tmdb_id,media_type,title,status,instance_id,book_format) VALUES
	      (10,2,2,0,'book','Private title','requested','books','both'),
	      (11,3,2,0,'book','Private title','requested','books','ebook'),
	      (12,3,2,0,'movie','Private title','requested',NULL,NULL),
	      (13,2,NULL,0,'tv','Private title','requested',NULL,NULL)`)
	exec(`INSERT INTO book_request_waiters(request_id,user_id,book_format) VALUES(10,2,'ebook'),(10,3,'audiobook'),(11,2,'ebook')`)
	exec(`INSERT INTO request_dispatch(request_id,format,state) VALUES(10,'ebook','complete'),(10,'audiobook','complete'),(11,'ebook','complete'),(12,'','complete')`)
	exec(`INSERT INTO issues(id,source,status,reporter_id,tmdb_id,media_type,title)
	      VALUES(1,'user','open',2,0,'movie','Private title')`)
	exec(`INSERT INTO issue_messages(issue_id,author_kind,author_id,body) VALUES(1,'admin',2,'Retained')`)
	exec(`INSERT INTO agent_actions(id,issue_id,kind,status,fingerprint,decided_by,decided_at)
	      VALUES(1,1,'rescan','executed','historical',2,CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO agent_approval_rules(id,problem_kind,action_kind,status,paused_reason,paused_at,paused_by_issue_id,created_by,seed_action_id,approved_count)
	      VALUES (1,'first','rescan','active',NULL,NULL,NULL,2,1,1),
	             (2,'second','rescan','paused','Original reason','2026-01-01',1,2,1,5),
	             (3,'unrelated','rescan','active',NULL,NULL,NULL,1,NULL,0)`)
	exec(`INSERT INTO request_tag_jobs(request_id,user_id,state) VALUES(10,2,'waiting')`)
	attempt := &plexAttempt{Flow: "synthetic", Expires: time.Now().Add(time.Hour)}
	svc.plexFlows.attempts[attempt.Flow] = attempt
	svc.oidcFlows.consents["plex"] = oidcConsent{Method: "plex"}
	svc.oidcFlows.consents["oidc"] = oidcConsent{Method: "oidc"}

	admin, err := svc.Login("admin", "testpass123", "Synthetic admin", "")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(svc)
	var committed, released int
	h.SetUserDeleteHook(func(id int64) (func(), func()) {
		return func() {
			committed++
			check(`SELECT COUNT(*) FROM users WHERE id=2`, 0)
		}, func() { released++ }
	})
	r := chi.NewRouter()
	r.With(svc.AuthMiddleware, RequirePermission(PermissionUsersManage)).
		Delete("/api/admin/users/{userID}", h.HandleDeleteUser)
	deleteTarget := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodDelete, "/api/admin/users/2", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		return res
	}
	if res := deleteTarget(login.AccessToken); res.Code != http.StatusBadRequest {
		t.Fatalf("self-delete status: %d", res.Code)
	}
	assertUnchanged := func() {
		t.Helper()
		for query, want := range map[string]int{
			`SELECT COUNT(*) FROM users WHERE id=2`:                                    1,
			`SELECT COUNT(*) FROM devices WHERE user_id=2`:                             1,
			`SELECT COUNT(*) FROM refresh_tokens WHERE user_id=2`:                      1,
			`SELECT COUNT(*) FROM connect_tokens WHERE user_id=2 OR created_by=2`:      2,
			`SELECT COUNT(*) FROM oidc_identities WHERE user_id=2`:                     1,
			`SELECT COUNT(*) FROM oauth_authorization_codes WHERE user_id=2`:           1,
			`SELECT COUNT(*) FROM oauth_refresh_tokens WHERE user_id=2`:                1,
			`SELECT COUNT(*) FROM plex_identities WHERE user_id=2`:                     1,
			`SELECT COUNT(*) FROM request_log WHERE user_id=2`:                         2,
			`SELECT COUNT(*) FROM request_log WHERE approved_by=2`:                     3,
			`SELECT COUNT(*) FROM book_request_waiters WHERE user_id=2`:                2,
			`SELECT COUNT(*) FROM issues WHERE reporter_id=2`:                          1,
			`SELECT COUNT(*) FROM issue_messages WHERE author_id=2`:                    1,
			`SELECT COUNT(*) FROM agent_actions WHERE decided_by=2`:                    1,
			`SELECT COUNT(*) FROM agent_approval_rules WHERE created_by=2`:             2,
			`SELECT COUNT(*) FROM agent_approval_rules WHERE id=1 AND status='active'`: 1,
			`SELECT COUNT(*) FROM deleted_users`:                                       0,
			`SELECT COUNT(*) FROM push_relay_cleanup`:                                  0,
		} {
			check(query, want)
		}
		if _, _, err := svc.AuthenticateToken(login.AccessToken); err != nil {
			t.Fatal("target session lost", err)
		}
		if committed != 0 || svc.plexFlows.get(attempt.Flow) != attempt || svc.oidcFlows.consents["plex"].Method != "plex" {
			t.Fatal("post-commit state changed on refusal")
		}
	}
	for _, tc := range []struct{ name, block, settle, text string }{
		{"parked shared owner", `UPDATE request_log SET status='pending',park_reason='author_import' WHERE id=10`, `UPDATE request_log SET status='requested',park_reason=NULL WHERE id=10`, "Request 10"},
		{"shared subscriber retry", `UPDATE request_dispatch SET state='retry' WHERE request_id=11`, `UPDATE request_dispatch SET state='complete' WHERE request_id=11`, "Request 11"},
		{"movie approver lease", `UPDATE request_dispatch SET state='processing' WHERE request_id=12`, `UPDATE request_dispatch SET state='complete' WHERE request_id=12`, "Movie request 12"},
		{"TV reconcile", `INSERT INTO request_tv_follows(request_id,state,pause_code,created_at,updated_at) VALUES(13,'paused','search_uncertain',1,1)`, `UPDATE request_tv_follows SET state='stopped' WHERE request_id=13`, "Stop following"},
		{"tag in flight", `UPDATE request_tag_jobs SET state='processing' WHERE request_id=10`, `UPDATE request_tag_jobs SET state='waiting' WHERE request_id=10`, "Requester tagging"},
		{"reporter gate", `UPDATE issues SET status='awaiting_user' WHERE id=1`, `UPDATE issues SET status='open' WHERE id=1`, "Issue 1"},
		{"rule in flight", `INSERT INTO agent_actions(issue_id,kind,status,fingerprint,auto_rule_id) VALUES(1,'rescan','executing','active',1)`, `UPDATE agent_actions SET status='executed' WHERE fingerprint='active'`, "Issue action"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(tc.block)
			res := deleteTarget(admin.AccessToken)
			if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), tc.text) ||
				strings.Contains(res.Body.String(), "Private title") {
				t.Fatalf("conflict: %d %s", res.Code, res.Body)
			}
			assertUnchanged()
			exec(tc.settle)
		})
	}
	exec(`CREATE TRIGGER fail_user_delete BEFORE DELETE ON users WHEN OLD.id=2
	      BEGIN SELECT RAISE(ABORT,'sensitive forced failure'); END`)
	if res := deleteTarget(admin.AccessToken); res.Code != http.StatusInternalServerError ||
		strings.Contains(res.Body.String(), "sensitive") {
		t.Fatalf("late failure: %d %s", res.Code, res.Body)
	}
	assertUnchanged()
	exec(`DROP TRIGGER fail_user_delete`)
	if res := deleteTarget(admin.AccessToken); res.Code != http.StatusOK {
		t.Fatalf("recovered delete: %d %s", res.Code, res.Body)
	}
	if committed != 1 || released != 10 || svc.plexFlows.get(attempt.Flow) != nil ||
		svc.oidcFlows.consents["plex"].Method != "" || svc.oidcFlows.consents["oidc"].Method != "oidc" {
		t.Fatalf("hooks and Plex state: committed=%d released=%d", committed, released)
	}
	if _, _, err := svc.AuthenticateToken(login.AccessToken); err == nil {
		t.Fatal("deleted session is still valid")
	}
	if _, err := svc.Refresh(login.RefreshToken); err == nil {
		t.Fatal("deleted refresh token is still valid")
	}
	for query, want := range map[string]int{
		`SELECT COUNT(*) FROM devices WHERE user_id=2`:                                         0,
		`SELECT COUNT(*) FROM refresh_tokens WHERE user_id=2`:                                  0,
		`SELECT COUNT(*) FROM connect_tokens WHERE user_id=2 OR created_by=2`:                  0,
		`SELECT COUNT(*) FROM oidc_identities WHERE user_id=2`:                                 0,
		`SELECT COUNT(*) FROM oauth_authorization_codes WHERE user_id=2`:                       0,
		`SELECT COUNT(*) FROM oauth_refresh_tokens WHERE user_id=2`:                            0,
		`SELECT COUNT(*) FROM plex_identities WHERE user_id=2`:                                 0,
		`SELECT COUNT(*) FROM user_instance_grants WHERE user_id=2`:                            0,
		`SELECT COUNT(*) FROM push_relay_cleanup`:                                              1,
		`SELECT COUNT(*) FROM push_tokens WHERE user_id=2`:                                     0,
		`SELECT COUNT(*) FROM request_log WHERE deleted_user_id=2 AND user_id IS NULL`:         2,
		`SELECT COUNT(*) FROM request_log WHERE deleted_approved_by=2 AND approved_by IS NULL`: 3,
		`SELECT COUNT(*) FROM book_request_waiters WHERE request_id=10 AND user_id=3`:          1,
		`SELECT COUNT(*) FROM deleted_book_request_waiters WHERE user_id=2`:                    2,
		`SELECT COUNT(*) FROM issues WHERE deleted_reporter_id=2 AND reporter_id IS NULL`:      1,
		`SELECT COUNT(*) FROM issue_messages WHERE deleted_author_id=2 AND author_id IS NULL`:  1,
		`SELECT COUNT(*) FROM agent_actions WHERE deleted_decided_by=2 AND decided_by IS NULL`: 1,
		`SELECT COUNT(*) FROM agent_approval_rules WHERE id=1 AND status='paused' AND deleted_created_by=2 AND created_by IS NULL AND paused_at IS NOT NULL AND approved_count=1 AND seed_action_id=1`:    1,
		`SELECT COUNT(*) FROM agent_approval_rules WHERE id=2 AND status='paused' AND deleted_created_by=2 AND paused_reason='Original reason' AND date(paused_at)='2026-01-01' AND paused_by_issue_id=1`: 1,
		`SELECT COUNT(*) FROM agent_approval_rules WHERE id=3 AND status='active' AND created_by=1`:                                                                                                       1,
		`SELECT COUNT(*) FROM request_tag_jobs WHERE request_id=10 AND state='cancelled'`:                                                                                                                 1,
		`SELECT COUNT(*) FROM pragma_foreign_key_check`: 0,
	} {
		check(query, want)
	}
}
