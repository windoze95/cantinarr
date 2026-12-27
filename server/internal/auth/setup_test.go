package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/db"
)

func TestSetupRejectsMissingProof(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	service := NewService(database, rand.Text())
	if err := service.PrepareSetupProof(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var wrong [setupTokenLength / 2]byte
	rand.Read(wrong[:])
	for _, proof := range []string{"", hex.EncodeToString(wrong[:])} {
		response := postSetup(NewHandler(service).HandleSetup, "setup-operator", rand.Text(), proof)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"setup_token_required"`) {
			t.Errorf("setup without a valid proof returned %d, want actionable 403", response.Code)
		}
		assertSetupWrites(t, database, 0)
	}

	proof, err := os.ReadFile(service.setupProof.path)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"username": "setup-operator", "password": rand.Text()})
	handler := NewHandler(service)
	for _, remote := range []string{"127.0.0.1:12345", "192.0.2.1:12345"} {
		token := strings.TrimSpace(string(proof))
		request := httptest.NewRequest(http.MethodPost, "/api/auth/setup?setup_token="+url.QueryEscape(token), strings.NewReader(string(body)))
		request.RemoteAddr = remote
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.HandleSetup(response, request)
		if response.Code != http.StatusForbidden {
			t.Errorf("proof outside the request body returned %d, want 403", response.Code)
		}
		assertSetupWrites(t, database, 0)
	}
}

func postSetup(handler http.HandlerFunc, username, password, proof string) *httptest.ResponseRecorder {
	payload := map[string]string{"username": username, "password": password}
	if proof != "" {
		payload["setup_token"] = proof
	}
	body, _ := json.Marshal(payload)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/auth/setup", strings.NewReader(string(body))))
	return response
}

func assertSetupWrites(t *testing.T, database *sql.DB, want int) {
	t.Helper()
	var users, devices, sessions, completed int
	err := database.QueryRow(`SELECT (SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM devices),
		(SELECT COUNT(*) FROM refresh_tokens), (SELECT COUNT(*) FROM settings WHERE key='setup_completed')`).
		Scan(&users, &devices, &sessions, &completed)
	if err != nil {
		t.Fatal(err)
	}
	if users != want || devices != want || sessions != want || completed != want {
		t.Fatalf("setup wrote users=%d devices=%d sessions=%d markers=%d, want %d each", users, devices, sessions, completed, want)
	}
}

func TestSetupProofLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, SetupTokenFilename)
	key, password := rand.Text(), rand.Text()
	start := func() (*sql.DB, *Service) {
		t.Helper()
		database, err := db.Open(filepath.Join(dir, "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		service := NewService(database, key)
		if err := service.MigrateSetupState(); err != nil {
			t.Fatal(err)
		}
		if err := service.PrepareSetupProof(dir); err != nil {
			t.Fatal(err)
		}
		return database, service
	}
	readProof := func() string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	database, _ := start()
	original := readProof()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 || len(original) != setupTokenLength {
		t.Fatal("expected a private, high-entropy setup token file")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	database, _ = start()
	if readProof() != original {
		t.Fatal("unused token changed after restart")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	database, service := start()
	proof := readProof()
	if proof == original {
		t.Fatal("operator reset did not replace the token")
	}
	handler := NewHandler(service)
	status := httptest.NewRecorder()
	handler.AuthStatus(status, httptest.NewRequest(http.MethodGet, "/api/auth/status", nil))
	var authStatus AuthStatusResponse
	if err := json.Unmarshal(status.Body.Bytes(), &authStatus); err != nil ||
		!authStatus.NeedsSetup || !authStatus.SetupTokenRequired || strings.Contains(status.Body.String(), proof) {
		t.Fatal("fresh status must advertise the capability without disclosing the token")
	}
	for _, invalid := range []string{original, ""} {
		response := postSetup(handler.HandleSetup, "operator", password, invalid)
		if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), original) {
			t.Fatalf("invalid setup returned %d or disclosed proof", response.Code)
		}
	}
	assertSetupWrites(t, database, 0)

	// Fail after the completion claim, user and device writes. The same proof
	// must still work when the transaction is retried.
	if _, err := database.Exec(`CREATE TRIGGER refuse_session BEFORE INSERT ON refresh_tokens
		BEGIN SELECT RAISE(ABORT, 'test session failure'); END`); err != nil {
		t.Fatal(err)
	}
	if response := postSetup(handler.HandleSetup, "operator", password, proof); response.Code != http.StatusInternalServerError {
		t.Fatalf("setup with a failed session write returned %d", response.Code)
	}
	assertSetupWrites(t, database, 0)
	if readProof() != proof {
		t.Fatal("precommit failure consumed the token")
	}
	if _, err := database.Exec(`DROP TRIGGER refuse_session`); err != nil {
		t.Fatal(err)
	}

	// Separate services and connections also share the database guard.
	otherDatabase, otherService := start()
	var concurrent sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 2)
	for i, candidate := range []*Service{service, otherService} {
		concurrent.Go(func() {
			username := []string{"operator", "other-operator"}[i]
			responses <- postSetup(NewHandler(candidate).HandleSetup, username, password, proof)
		})
	}
	concurrent.Wait()
	close(responses)
	var winner string
	conflicts := 0
	for response := range responses {
		if strings.Contains(response.Body.String(), proof) {
			t.Fatal("setup disclosed its proof")
		}
		switch response.Code {
		case http.StatusCreated:
			var tokens TokenResponse
			if err := json.Unmarshal(response.Body.Bytes(), &tokens); err != nil ||
				tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.DeviceID == "" ||
				tokens.User.Role != RoleAdmin {
				t.Fatal("setup did not return its normal admin session")
			}
			winner = tokens.User.Username
		case http.StatusConflict:
			conflicts++
		default:
			t.Errorf("concurrent setup returned %d", response.Code)
		}
	}
	if winner == "" || conflicts != 1 {
		t.Fatal("expected exactly one successful setup")
	}
	assertSetupWrites(t, database, 1)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed setup left the proof file")
	}
	if response := postSetup(handler.HandleSetup, "operator", password, proof); response.Code != http.StatusConflict {
		t.Fatalf("setup replay returned %d", response.Code)
	}
	if err := otherDatabase.Close(); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate a crash after commit but before file cleanup.
	if err := os.WriteFile(path, []byte(proof+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	database, service = start()
	handler = NewHandler(service)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restart did not clean the stale proof")
	}
	if response := postSetup(handler.HandleSetup, "operator", password, proof); response.Code != http.StatusConflict {
		t.Fatalf("setup replay after restart returned %d", response.Code)
	}
	assertSetupWrites(t, database, 1)
	var login TokenResponse
	response := postSetup(handler.Login, winner, password, "")
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &login) != nil ||
		login.RefreshToken == "" || login.User.Role != RoleAdmin {
		t.Fatalf("ordinary login after restart returned %d or no admin session", response.Code)
	}
}

func TestSetupMigratesPopulatedDatabase(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := NewService(database, rand.Text())
	password := rand.Text()
	if err := service.EnsureAdmin(password); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`DELETE FROM settings WHERE key='setup_completed'`); err != nil {
		t.Fatal(err)
	}
	if err := service.MigrateSetupState(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := service.PrepareSetupProof(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, SetupTokenFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy populated database received a proof file")
	}
	var marker string
	if err := database.QueryRow(`SELECT value FROM settings WHERE key='setup_completed'`).Scan(&marker); err != nil || marker != "true" {
		t.Fatal("legacy database did not get its completion marker")
	}
	if response := postSetup(NewHandler(service).Login, "admin", password, ""); response.Code != http.StatusOK {
		t.Fatalf("legacy admin login returned %d", response.Code)
	}
}

func TestSetupProofRejectsUnsafeFiles(t *testing.T) {
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service := NewService(database, rand.Text())
	dir := t.TempDir()
	path := filepath.Join(dir, SetupTokenFilename)
	if err := os.WriteFile(path, []byte(rand.Text()), 0600); err != nil {
		t.Fatal(err)
	}
	if err := service.PrepareSetupProof(dir); err == nil {
		t.Fatal("malformed setup token accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := service.PrepareSetupProof(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := service.PrepareSetupProof(dir); err == nil {
		t.Fatal("public setup token accepted")
	}
	target := filepath.Join(dir, "target")
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := service.PrepareSetupProof(dir); err == nil {
		t.Fatal("symlinked setup token accepted")
	}
}
