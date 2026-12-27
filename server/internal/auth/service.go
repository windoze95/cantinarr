package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/windoze95/cantinarr-server/internal/mediaserver"
	"github.com/windoze95/cantinarr-server/internal/requestquota"
	"github.com/windoze95/cantinarr-server/internal/secrets"
	"golang.org/x/crypto/bcrypt"
)

// hashToken returns a hex-encoded SHA-256 hash of the given token string.
func hashToken(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

var (
	ErrInvalidCredentials    = errors.New("invalid credentials")
	ErrUserExists            = errors.New("username already taken")
	ErrTokenExpired          = errors.New("connect token has expired")
	ErrTokenRedeemed         = errors.New("connect token has already been used")
	ErrTokenNotFound         = errors.New("connect token not found")
	ErrDeviceRevoked         = errors.New("device has been revoked")
	ErrDeviceNotFound        = errors.New("device not found")
	ErrSetupAlreadyComplete  = errors.New("setup has already been completed")
	ErrSetupProofRequired    = errors.New("a valid setup token is required")
	ErrUserNotFound          = errors.New("user not found")
	ErrInvalidRole           = errors.New("invalid role")
	ErrLastAdmin             = errors.New("cannot remove the last admin")
	ErrCannotDeleteSelf      = errors.New("cannot delete your own account")
	ErrPasswordTooShort      = errors.New("password is too short")
	ErrPasswordNotAllowed    = errors.New("password sign-in is not enabled for this account")
	ErrPasskeyNotAllowed     = errors.New("passkeys are not enabled for this account")
	ErrCannotModifyAdmin     = errors.New("cannot change sign-in methods for an admin")
	ErrInvalidPlexEmail      = errors.New("invalid email address")
	ErrSharedAIAccessRevoked = errors.New("shared AI access has been revoked")
	ErrPermissionDenied      = errors.New("permission denied")
	// ErrChildCannotBeAdmin refuses to promote a kids account: an admin
	// manages every title, so the account's limits come off first, on
	// purpose, before the role changes.
	ErrChildCannotBeAdmin = errors.New("turn off the kids account first")
	// ErrAuthUnavailable marks a failure to *evaluate* credentials (DB error,
	// signing error) as opposed to a rejection of them. Handlers must map it to
	// a 5xx, never a 401: clients treat a 401 as "this session is dead" and
	// erase their stored tokens, so answering a transient fault with 401 logs
	// the user out permanently.
	ErrAuthUnavailable = errors.New("authentication temporarily unavailable")
)

// minPasswordLength is the minimum length for an account password. It matches
// the check enforced during first-run setup.
const minPasswordLength = 8

const (
	// opaqueRefreshPrefix marks the current refresh-token scheme: an opaque
	// random secret validated purely against the refresh_tokens table. Device
	// sessions built on it never expire, never rotate, and do not depend on
	// the JWT secret — a session survives server restarts, upgrades, JWT
	// secret changes, and any amount of idle time. The ONLY ways to end one
	// are explicit: revoke the device or delete the user. That is the product
	// contract for passwordless household accounts (a connect link is
	// redeemed once; the resulting session must never silently die).
	opaqueRefreshPrefix = "cnr1."

	// legacyRefreshMinLifetime separates legacy JWT *refresh* tokens (issued
	// with 30- or 365-day expiries by older versions) from that era's
	// 15-minute access tokens. Current access tokens are long-lived, so the
	// lifetime bar no longer discriminates them — their explicit "access"
	// scope does (the amnesty gate rejects any scoped token). The bar stays
	// for the legacy population it was built for.
	legacyRefreshMinLifetime = 24 * time.Hour
)

// refreshNeverExpires is the expires_at sentinel stored for opaque refresh
// tokens. The column is NOT NULL in existing databases, so "no expiry" is a
// date the periodic cleanup can never reach.
var refreshNeverExpires = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// passwordAllowed reports whether the account may use password sign-in. Admins
// are always allowed so an install can never be locked out of its own server.
func passwordAllowed(u *User) bool {
	return u.Role == RoleAdmin || u.PasswordEnabled
}

// passkeyAllowed reports whether the account may register and use passkeys.
// Admins are always allowed.
func passkeyAllowed(u *User) bool {
	return u.Role == RoleAdmin || u.PasskeyEnabled
}

type Claims struct {
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
	Role     string `json:"role"`
	DeviceID string `json:"device_id,omitempty"`
	Scope    string `json:"scope,omitempty"`
	jwt.RegisteredClaims
}

type Service struct {
	grantAdded func(int64, string)
	// Serializes credential issuance and policy changes. Provider requests run
	// outside this lock; their configuration and initiating session are checked
	// again before any account, grant, or session is committed.
	policyMu                sync.Mutex
	oidcCipher              *secrets.Cipher
	oidcFlows               *oidcFlowStore
	plexFlows               *plexFlowStore
	plexDirectory           PlexDirectory
	plexBaseURL             string
	db                      *sql.DB
	setupProof              *setupProof
	jwtSecret               []byte
	webauthnSessions        *SessionStore
	webauthnOrigins         []string
	appleAppIDs             []string
	androidCertFingerprints []string
}

type WebAuthnConfig struct {
	ExtraOrigins            []string
	AppleAppIDs             []string
	AndroidCertFingerprints []string
}

func NewService(db *sql.DB, jwtSecret string, webauthnConfig ...WebAuthnConfig) *Service {
	var extraOrigins []string
	var appleAppIDs []string
	var androidCertFingerprints []string
	if len(webauthnConfig) > 0 {
		cfg := webauthnConfig[0]
		extraOrigins = append(extraOrigins, cfg.ExtraOrigins...)
		appleAppIDs = append(appleAppIDs, cfg.AppleAppIDs...)
		androidCertFingerprints = append(
			androidCertFingerprints,
			cfg.AndroidCertFingerprints...,
		)
	}
	return &Service{
		oidcFlows:               newOIDCFlowStore(),
		plexFlows:               newPlexFlowStore(),
		plexBaseURL:             "https://plex.tv",
		db:                      db,
		jwtSecret:               []byte(jwtSecret),
		webauthnSessions:        NewSessionStore(),
		webauthnOrigins:         extraOrigins,
		appleAppIDs:             appleAppIDs,
		androidCertFingerprints: androidCertFingerprints,
	}
}

// EnsureAdmin creates a default "admin" user from the CANTINARR_ADMIN_PASSWORD env var.
// Deprecated: Use the interactive setup wizard instead. This is kept for backward
// compatibility and will be removed in a future version.
func (s *Service) EnsureAdmin(adminPassword string) error {
	if adminPassword == "" {
		return nil
	}
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return fmt.Errorf("check users: %w", err)
	}
	if count > 0 {
		return nil
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	_, err = s.db.Exec("INSERT INTO users (username, password_hash, role, password_enabled, passkey_enabled, ai_shared_enabled) VALUES (?, ?, ?, 1, 1, 1)", "admin", string(hash), "admin")
	if err != nil {
		return fmt.Errorf("create admin: %w", err)
	}
	// Mark setup as complete since we created a user via env var
	_, _ = s.db.Exec("INSERT OR IGNORE INTO settings (key, value) VALUES ('setup_completed', 'true')")
	return nil
}

// IsSetupComplete checks whether initial setup has been completed.
func (s *Service) IsSetupComplete() bool {
	complete, _ := s.setupComplete()
	return complete
}

// Setup creates the initial admin account during first-run setup.
func (s *Service) Setup(username, password, deviceName, hardwareID, proof string) (*TokenResponse, error) {
	complete, err := s.setupComplete()
	if err != nil {
		return nil, err
	}
	if complete {
		return nil, ErrSetupAlreadyComplete
	}
	if !s.setupProof.matches(proof) {
		return nil, ErrSetupProofRequired
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hash password: %w", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	// Take the SQLite write lock with the first statement. The guard and all
	// setup writes commit together, so a losing request cannot create a session.
	result, err := tx.Exec(`INSERT INTO settings (key, value)
		SELECT 'setup_completed', 'true' WHERE NOT EXISTS (SELECT 1 FROM users)
		ON CONFLICT(key) DO UPDATE SET value = 'true' WHERE settings.value <> 'true'`)
	if err != nil {
		return nil, fmt.Errorf("mark setup complete: %w", err)
	}
	claimed, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("check setup claim: %w", err)
	}
	if claimed == 0 {
		return nil, ErrSetupAlreadyComplete
	}

	result, err = tx.Exec(
		"INSERT INTO users (username, password_hash, role, password_enabled, passkey_enabled, ai_shared_enabled) VALUES (?, ?, ?, 1, 1, 1)",
		username, string(hash), "admin",
	)
	if err != nil {
		return nil, fmt.Errorf("create initial administrator: %w", err)
	}
	userID, err := result.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("read initial administrator ID: %w", err)
	}

	if deviceName == "" {
		deviceName = "Unknown Device"
	}
	deviceID := uuid.New().String()
	_, err = tx.Exec(
		"INSERT INTO devices (id, user_id, device_name, hardware_id) VALUES (?, ?, ?, ?)",
		deviceID, userID, deviceName, hardwareID,
	)
	if err != nil {
		return nil, fmt.Errorf("create device: %w", err)
	}

	user := &User{
		ID:       userID,
		Username: username,
		Role:     "admin",
	}
	resp, err := s.issueTokens(tx, user, deviceID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit setup: %w", err)
	}
	// The committed marker prevents reuse even if the file cannot be removed.
	_ = os.Remove(s.setupProof.path)
	s.sweepLegacyRefreshTokens()
	resp.DeviceID = deviceID
	return resp, nil
}

// MigrateSetupState ensures the setup_completed flag is consistent.
// If users exist but setup_completed is not set, it inserts it.
// This handles existing deployments upgrading to the setup wizard.
func (s *Service) MigrateSetupState() error {
	_, err := s.db.Exec(`INSERT INTO settings (key, value)
		SELECT 'setup_completed', 'true' WHERE EXISTS (SELECT 1 FROM users)
		ON CONFLICT(key) DO UPDATE SET value = 'true' WHERE settings.value <> 'true'`)
	if err != nil {
		return fmt.Errorf("migrate setup state: %w", err)
	}
	return nil
}

func (s *Service) setupComplete() (bool, error) {
	var complete bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM settings WHERE key = 'setup_completed' AND value = 'true')
		OR EXISTS (SELECT 1 FROM users)`).Scan(&complete)
	return complete, err
}

func (s *Service) Login(username, password, deviceName, hardwareID string) (*TokenResponse, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	user, err := s.getUserByUsername(username)
	if err != nil {
		return nil, ErrInvalidCredentials
	}
	if !passwordAllowed(user) {
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}

	if err := s.requireLocalSignIn(user.ID); err != nil {
		return nil, err
	}

	deviceID, err := s.upsertDevice(user.ID, deviceName, hardwareID)
	if err != nil {
		return nil, err
	}

	resp, err := s.generateTokens(user, deviceID)
	if err != nil {
		return nil, err
	}
	resp.DeviceID = deviceID
	return resp, nil
}

// SetPassword creates or replaces a user's password. It backs self-service
// password creation — so users on plain HTTP, where passkeys require a secure
// context and are unavailable, can sign in with a password and authorize MCP
// clients — and password resets after an admin-issued connect link is redeemed.
//
// A valid session (enforced by the auth middleware) is sufficient to set the
// password; no current password is required. This matches passkey registration,
// which also re-uses the existing session without re-auth, and it is what lets
// the connect-link reset flow recover a user who has forgotten their password.
func (s *Service) SetPassword(userID int64, newPassword string) error {
	user, err := s.getUserByID(userID)
	if err != nil {
		return ErrUserNotFound
	}
	if !passwordAllowed(user) {
		return ErrPasswordNotAllowed
	}
	if len(newPassword) < minPasswordLength {
		return ErrPasswordTooShort
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	if _, err := s.db.Exec(
		"UPDATE users SET password_hash = ? WHERE id = ?",
		string(hash), userID,
	); err != nil {
		return fmt.Errorf("update password: %w", err)
	}
	return nil
}

// SetPlexEmail stores the email the user wants their Plex invite sent to and
// reports whether it actually changed, so callers can skip re-notifying admins
// when a user resubmits the same address. The address is stored in its
// canonical spelling (mediaserver.CanonicalEmail) — it is the identity the
// media-access service keys Plex shares by — and validated for shape only:
// plex.tv's own answer is the real validation.
func (s *Service) SetPlexEmail(userID int64, email string) (bool, error) {
	email = mediaserver.CanonicalEmail(email)
	if !mediaserver.ValidEmail(email) {
		return false, ErrInvalidPlexEmail
	}

	user, err := s.getUserByID(userID)
	if err != nil {
		return false, ErrUserNotFound
	}
	if user.PlexEmail == email {
		return false, nil
	}

	if _, err := s.db.Exec("UPDATE users SET plex_email = ? WHERE id = ?", email, userID); err != nil {
		return false, fmt.Errorf("update plex email: %w", err)
	}
	return true, nil
}

// plexInvitedAt derives the "invite sent" stamp older apps read from the
// Plex account rows the media-access service keeps: the earliest live (not
// switched-off) Plex row is when the user's invite went out. The users
// column of the same name is no longer written; it stays in the schema
// because the migration ledger is append-only.
func (s *Service) plexInvitedAt(userID int64) *time.Time {
	var at sql.NullTime
	err := s.db.QueryRow(
		`SELECT a.created_at FROM user_media_server_accounts a
		   JOIN service_instances si ON si.id = a.instance_id
		  WHERE a.user_id = ? AND si.service_type = 'plex' AND a.disabled_at IS NULL
		  ORDER BY a.created_at LIMIT 1`, userID,
	).Scan(&at)
	if err != nil || !at.Valid {
		return nil
	}
	t := at.Time
	return &t
}

// plexInvitedAtByUser is plexInvitedAt for every user at once (ListUsers).
func (s *Service) plexInvitedAtByUser() (map[int64]time.Time, error) {
	rows, err := s.db.Query(
		`SELECT a.user_id, a.created_at FROM user_media_server_accounts a
		   JOIN service_instances si ON si.id = a.instance_id
		  WHERE si.service_type = 'plex' AND a.disabled_at IS NULL
		  ORDER BY a.user_id, a.created_at`,
	)
	if err != nil {
		return nil, fmt.Errorf("query plex invites: %w", err)
	}
	defer rows.Close()
	out := map[int64]time.Time{}
	for rows.Next() {
		var userID int64
		var at time.Time
		if err := rows.Scan(&userID, &at); err != nil {
			return nil, fmt.Errorf("scan plex invite: %w", err)
		}
		if _, seen := out[userID]; !seen {
			out[userID] = at
		}
	}
	return out, rows.Err()
}

// Refresh exchanges a refresh token for a fresh access token. This is the one
// call that keeps a passwordless session alive, so its failure contract is
// strict: it returns ErrInvalidCredentials / ErrDeviceRevoked ONLY when the
// session is genuinely dead (token forged or revoked, device revoked, user
// deleted). Every fault in *evaluating* the token wraps ErrAuthUnavailable so
// the handler answers 503 and the client retries instead of logging out.
func (s *Service) Refresh(refreshToken string) (*TokenResponse, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if strings.HasPrefix(refreshToken, opaqueRefreshPrefix) {
		return s.refreshOpaque(refreshToken)
	}
	return s.refreshLegacyJWT(refreshToken)
}

// refreshOpaque validates a current-scheme refresh token against the store and
// issues a new access token. The refresh token itself is returned unchanged:
// no rotation means there is no rotated value the client can fail to persist,
// so a crash, a lost response, or server downtime mid-refresh can never strand
// a device. Replay containment comes from device revocation, not rotation.
func (s *Service) refreshOpaque(refreshToken string) (*TokenResponse, error) {
	var (
		deviceID string
		userID   int64
	)
	err := s.db.QueryRow(
		"SELECT device_id, user_id FROM refresh_tokens WHERE token_hash = ?",
		hashToken(refreshToken),
	).Scan(&deviceID, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		// Never issued, or deleted by device revocation / user deletion.
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("%w: look up refresh token: %v", ErrAuthUnavailable, err)
	}

	if err := s.requireActiveDevice(deviceID, userID); err != nil {
		return nil, err
	}
	user, err := s.getUserForAuth(userID)
	if err != nil {
		return nil, err
	}

	accessToken, err := s.signAccessToken(user, deviceID)
	if err != nil {
		return nil, err
	}
	return &TokenResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		User:         userWithPermissions(user),
		DeviceID:     deviceID,
	}, nil
}

// refreshLegacyJWT is the amnesty path for refresh tokens issued before the
// opaque scheme: JWTs whose 30/365-day expiry, single-use rotation, and store
// row made sessions die from idle time, crash-vs-rotation races, restores, or
// restarts. A legacy token is accepted when its signature verifies and its
// device is still authorized — deliberately ignoring its baked-in expiry and
// whether its store row was rotated or lost, because the device row is the
// real authority and admins revoke devices, not tokens. On success the client
// is migrated to an opaque token and never touches this path again.
//
// The gate is strict about what counts as a refresh token: audience-free,
// scope-free, device-bound, and minted with a multi-day lifetime. Access
// tokens (stamped with an explicit scope) and OAuth tokens (audience-bound)
// can never pass, and forgeries still fail the signature check.
func (s *Service) refreshLegacyJWT(tokenStr string) (*TokenResponse, error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithoutClaimsValidation(),
	)
	token, err := parser.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		return s.jwtSecret, nil
	})
	if err != nil || !token.Valid {
		return nil, ErrInvalidCredentials
	}
	claims, ok := token.Claims.(*Claims)
	if !ok {
		return nil, ErrInvalidCredentials
	}
	if len(claims.Audience) > 0 || claims.Scope != "" || claims.DeviceID == "" {
		return nil, ErrInvalidCredentials
	}
	if claims.ExpiresAt == nil || claims.IssuedAt == nil ||
		claims.ExpiresAt.Sub(claims.IssuedAt.Time) < legacyRefreshMinLifetime {
		return nil, ErrInvalidCredentials
	}

	if err := s.requireActiveDevice(claims.DeviceID, claims.UserID); err != nil {
		return nil, err
	}
	user, err := s.getUserForAuth(claims.UserID)
	if err != nil {
		return nil, err
	}

	// Migrate: issue the opaque pair. The legacy row (if any) is left to age
	// out via the expires_at cleanup; nothing consults it anymore.
	resp, err := s.generateTokens(user, claims.DeviceID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAuthUnavailable, err)
	}
	resp.DeviceID = claims.DeviceID
	return resp, nil
}

// Device activity is display metadata, so a minute of precision is enough.
// Writing it for every API/image request serializes homepage loads on disk.
const deviceActivityInterval = time.Minute

// requireActiveDevice confirms the device row exists, belongs to userID, and
// is not revoked on every call. Only the last_seen_at write is throttled;
// identity, role, and sign-in policy are never cached.
func (s *Service) requireActiveDevice(deviceID string, userID int64) error {
	snapshot, err := s.authoritativeSession(context.Background(), userID, deviceID)
	if err != nil {
		return err
	}

	now := time.Now()
	if snapshot.lastSeenAt.Valid && !snapshot.lastSeenAt.Time.After(now) && now.Sub(snapshot.lastSeenAt.Time) < deviceActivityInterval {
		return nil
	}
	// Concurrent requests may have read the same old timestamp. Compare the
	// exact stored value so only one updates it, including legacy timestamps
	// written in a local timezone or by SQLite's CURRENT_TIMESTAMP default.
	// A failed activity write remains best-effort, as before.
	_, _ = s.db.Exec(
		`UPDATE devices SET last_seen_at = ?
		 WHERE id = ? AND user_id = ? AND revoked_at IS NULL
		 AND CAST(last_seen_at AS TEXT) IS ?`,
		now, deviceID, userID, snapshot.lastSeenValue,
	)
	return nil
}

// getUserForAuth loads a user for a credential check: a missing row is a
// rejection (account deleted), any other failure is ErrAuthUnavailable.
func (s *Service) getUserForAuth(userID int64) (*User, error) {
	user, err := s.getUserByID(userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, fmt.Errorf("%w: load user: %v", ErrAuthUnavailable, err)
	}
	return user, nil
}

func (s *Service) GetUser(userID int64) (*User, error) {
	user, err := s.getUserByID(userID)
	if err != nil {
		return nil, err
	}
	withPerms := userWithPermissions(user)
	return &withPerms, nil
}

func (s *Service) CreateConnectToken(createdBy int64, name, serverURL string) (*CreateConnectTokenResponse, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.Exec("INSERT INTO users(username,password_hash,role) VALUES (?,'','user') ON CONFLICT(username) DO NOTHING", name)
	if err != nil {
		return nil, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	var userID int64
	if err = tx.QueryRow("SELECT id FROM users WHERE username=?", name).Scan(&userID); err != nil {
		return nil, err
	}
	var added []string
	if n == 1 {
		added, err = autoAssignUser(tx, userID)
		if err != nil {
			return nil, err
		}
	}
	response, err := issueConnectToken(tx, createdBy, userID, serverURL)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.notifyAutoAssignments(userID, added)
	return response, nil
}

// CreateImportUser requires a new account. An import's remote username never
// authorizes access to a local namesake, including one created concurrently.
func (s *Service) CreateImportUser(createdBy int64, name, serverURL string) (int64, *CreateConnectTokenResponse, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, nil, ErrAuthUnavailable
	}
	defer tx.Rollback()
	row, err := tx.Exec("INSERT INTO users(username,password_hash,role) VALUES (?,'','user') ON CONFLICT(username) DO NOTHING", name)
	if err != nil {
		return 0, nil, ErrAuthUnavailable
	}
	if n, err := row.RowsAffected(); err != nil || n != 1 {
		return 0, nil, ErrUserExists
	}
	id, err := row.LastInsertId()
	if err != nil {
		return 0, nil, ErrAuthUnavailable
	}
	added, err := autoAssignUser(tx, id)
	if err != nil {
		return 0, nil, err
	}
	response, err := issueConnectToken(tx, createdBy, id, serverURL)
	if err != nil {
		return 0, nil, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, ErrAuthUnavailable
	}
	s.notifyAutoAssignments(id, added)
	return id, response, nil
}

func issueConnectToken(q interface {
	Exec(string, ...any) (sql.Result, error)
}, createdBy, userID int64, serverURL string) (*CreateConnectTokenResponse, error) {

	// Generate 32-byte random token (64 hex chars)
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("generate token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)

	expiresAt := time.Now().Add(7 * 24 * time.Hour)
	// Issuing a link supersedes this user's outstanding one, which is what the
	// admin UI promises ("it replaces any previous link") and what reissuing
	// is for: an admin who re-invites because the old link went to the wrong
	// chat has to actually kill it, not add a second working key that lives
	// out its full seven days. Redeemed rows stay for the audit trail.
	if _, err := q.Exec(
		"DELETE FROM connect_tokens WHERE user_id = ? AND redeemed_at IS NULL", userID,
	); err != nil {
		return nil, fmt.Errorf("supersede previous connect tokens: %w", err)
	}
	_, err := q.Exec(
		"INSERT INTO connect_tokens (token, user_id, created_by, expires_at) VALUES (?, ?, ?, ?)",
		token, userID, createdBy, expiresAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert connect token: %w", err)
	}

	link := fmt.Sprintf("cantinarr://connect?token=%s&server=%s", token, url.QueryEscape(serverURL))
	return &CreateConnectTokenResponse{Link: link, ExpiresAt: expiresAt}, nil
}

// upsertDevice binds a session to a device row for userID. When hardwareID is
// non-empty it reuses the user's existing non-revoked row for the same physical
// device (refreshing its name and last_seen) so reconnects don't accumulate
// duplicate entries; otherwise it always inserts. deviceName falls back to a
// generic label so every row is non-empty. Returns the device id. Shared by all
// app auth paths (connect link, password login, setup, passkey) so a device is
// named and deduped identically no matter how the session was established.
func (s *Service) upsertDevice(userID int64, deviceName, hardwareID string) (string, error) {
	if deviceName == "" {
		deviceName = "Unknown Device"
	}
	if hardwareID != "" {
		var existingID string
		err := s.db.QueryRow(
			`SELECT id FROM devices
			 WHERE user_id = ? AND hardware_id = ? AND revoked_at IS NULL AND auth_method = 'local'
			 ORDER BY last_seen_at DESC LIMIT 1`,
			userID, hardwareID,
		).Scan(&existingID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("lookup device: %w", err)
		}
		if existingID != "" {
			if _, err := s.db.Exec(
				"UPDATE devices SET device_name = ?, last_seen_at = ? WHERE id = ?",
				deviceName, time.Now(), existingID,
			); err != nil {
				return "", fmt.Errorf("update device: %w", err)
			}
			return existingID, nil
		}
	}
	deviceID := uuid.New().String()
	if _, err := s.db.Exec(
		"INSERT INTO devices (id, user_id, device_name, hardware_id) VALUES (?, ?, ?, ?)",
		deviceID, userID, deviceName, hardwareID,
	); err != nil {
		return "", fmt.Errorf("create device: %w", err)
	}
	return deviceID, nil
}

func (s *Service) RedeemConnectToken(token, deviceName, hardwareID string) (*TokenResponse, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	var ct ConnectToken
	err := s.db.QueryRow(
		"SELECT token, user_id, created_by, expires_at, redeemed_at FROM connect_tokens WHERE token = ?", token,
	).Scan(&ct.Token, &ct.UserID, &ct.CreatedBy, &ct.ExpiresAt, &ct.RedeemedAt)
	if err != nil {
		return nil, ErrTokenNotFound
	}
	if ct.RedeemedAt != nil {
		return nil, ErrTokenRedeemed
	}
	if time.Now().After(ct.ExpiresAt) {
		return nil, ErrTokenExpired
	}

	if err := s.requireConnectSignIn(); err != nil {
		return nil, err
	}

	// Claim the single-use token atomically. The redeemed_at IS NULL guard means
	// only the first of two concurrent redemptions of the same leaked link marks
	// the row; the loser affects zero rows and is rejected before it can mint a
	// second authenticated device session.
	now := time.Now()
	result, err := s.db.Exec(
		"UPDATE connect_tokens SET redeemed_at = ? WHERE token = ? AND redeemed_at IS NULL", now, token,
	)
	if err != nil {
		return nil, fmt.Errorf("mark token redeemed: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected == 0 {
		return nil, ErrTokenRedeemed
	}

	deviceID, err := s.upsertDevice(ct.UserID, deviceName, hardwareID)
	if err != nil {
		return nil, err
	}

	user, err := s.getUserByID(ct.UserID)
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}

	resp, err := s.generateTokens(user, deviceID)
	if err != nil {
		return nil, err
	}
	resp.DeviceID = deviceID
	return resp, nil
}

func (s *Service) ListDevices() ([]DeviceInfo, error) {
	rows, err := s.db.Query(`
		SELECT d.id, d.user_id, u.username, d.device_name, d.created_at, d.last_seen_at
		FROM devices d
		JOIN users u ON u.id = d.user_id
		WHERE d.revoked_at IS NULL
		ORDER BY d.last_seen_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("query devices: %w", err)
	}
	defer rows.Close()

	var devices []DeviceInfo
	for rows.Next() {
		var d DeviceInfo
		if err := rows.Scan(&d.ID, &d.UserID, &d.Username, &d.DeviceName, &d.CreatedAt, &d.LastSeenAt); err != nil {
			return nil, fmt.Errorf("scan device: %w", err)
		}
		devices = append(devices, d)
	}
	if devices == nil {
		devices = []DeviceInfo{}
	}
	return devices, nil
}

func (s *Service) RevokeDevice(deviceID string) error {
	result, err := s.db.Exec(
		"UPDATE devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL",
		time.Now(), deviceID,
	)
	if err != nil {
		return fmt.Errorf("revoke device: %w", err)
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return ErrDeviceNotFound
	}
	// Invalidate all refresh tokens for this device
	_, _ = s.db.Exec("DELETE FROM refresh_tokens WHERE device_id = ?", deviceID)
	_, _ = s.db.Exec("DELETE FROM oauth_refresh_tokens WHERE device_id = ?", deviceID)
	return nil
}

// HasNonAdminUsers reports whether the optional Add people setup step has been
// completed, without loading account details or granting access.
func (s *Service) HasNonAdminUsers() (bool, error) {
	var exists bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM users WHERE role != 'admin')").Scan(&exists)
	return exists, err
}

// ListUsers returns every account enriched with device counts, password state,
// and whether an unredeemed connect-link invite is still outstanding.
func (s *Service) ListUsers() ([]UserSummary, error) {
	// Read the derived Plex stamps first: SQLite hands this process one
	// connection, so a second query while the users rows are still open would
	// wait on itself forever.
	invitedAt, err := s.plexInvitedAtByUser()
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`
		SELECT
			u.id,
			u.username,
			u.role,
			u.created_at,
			u.password_hash != '' AS has_password,
			u.password_enabled,
			u.passkey_enabled,
			u.ai_shared_enabled,
			u.plex_email,
			(SELECT COUNT(*) FROM devices d WHERE d.user_id = u.id AND d.revoked_at IS NULL) AS device_count,
			EXISTS(
				SELECT 1 FROM connect_tokens ct
				WHERE ct.user_id = u.id AND ct.redeemed_at IS NULL AND ct.expires_at > ?
			) AS has_pending_invite,
			EXISTS(SELECT 1 FROM user_content_policies p WHERE p.user_id = u.id) AS child,
			EXISTS(SELECT 1 FROM oidc_identities oi WHERE oi.user_id=u.id)
		FROM users u
		ORDER BY u.id
	`, time.Now())
	if err != nil {
		return nil, fmt.Errorf("query users: %w", err)
	}
	defer rows.Close()

	var users []UserSummary
	for rows.Next() {
		var u UserSummary
		if err := rows.Scan(
			&u.ID, &u.Username, &u.Role, &u.CreatedAt,
			&u.HasPassword, &u.PasswordEnabled, &u.PasskeyEnabled, &u.AISharedEnabled, &u.PlexEmail,
			&u.DeviceCount, &u.HasPendingInvite, &u.Child, &u.SSOLinked,
		); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		if at, ok := invitedAt[u.ID]; ok {
			t := at
			u.PlexInvitedAt = &t
		}
		u.Permissions = PermissionsForRole(u.Role)
		users = append(users, u)
	}
	if users == nil {
		users = []UserSummary{}
	}
	return users, nil
}

// SetUserAISharedAccess grants or revokes use of the administrator-funded AI
// profile. It deliberately does not delete or modify the user's personal AI
// settings and credentials.
func (s *Service) SetUserAISharedAccess(userID int64, enabled bool) (*UserSummary, error) {
	result, err := s.db.Exec("UPDATE users SET ai_shared_enabled = ? WHERE id = ?", enabled, userID)
	if err != nil {
		return nil, fmt.Errorf("update shared AI access: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("count shared AI access update: %w", err)
	}
	if affected != 1 {
		return nil, ErrUserNotFound
	}
	return s.userSummaryByID(userID)
}

// UpdateUserRole changes a user's role. It rejects unknown roles and refuses to
// demote the last remaining admin so an install can never be locked out.
func (s *Service) UpdateUserRole(userID int64, role string) (*UserSummary, error) {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if role != RoleAdmin && role != RoleUser {
		return nil, ErrInvalidRole
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	var currentRole string
	if err := tx.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&currentRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("load user: %w", err)
	}

	if currentRole == RoleAdmin && role != RoleAdmin {
		if err := protectOIDCRecovery(tx, userID); err != nil {
			return nil, err
		}
		var adminCount int
		if err := tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = ?", RoleAdmin).Scan(&adminCount); err != nil {
			return nil, fmt.Errorf("count admins: %w", err)
		}
		if adminCount <= 1 {
			return nil, ErrLastAdmin
		}
	}

	// A kids account is never promoted in place: the policy store refuses a
	// row for an admin inside its own transaction, and this check inside
	// ours closes the other direction, so no account is ever both.
	if role == RoleAdmin && currentRole != RoleAdmin {
		var child bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM user_content_policies WHERE user_id = ?)", userID).Scan(&child); err != nil {
			return nil, fmt.Errorf("check kids account: %w", err)
		}
		if child {
			return nil, ErrChildCannotBeAdmin
		}
	}

	if _, err := tx.Exec("UPDATE users SET role = ? WHERE id = ?", role, userID); err != nil {
		return nil, fmt.Errorf("update role: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit role change: %w", err)
	}

	return s.userSummaryByID(userID)
}

// SetUserAuthMethods enables or disables password and/or passkey sign-in for a
// user. Enabling lets the user create that credential; disabling is a real
// revoke — it clears the stored password / deletes the user's passkeys so the
// method stops working immediately (the user's existing device session is left
// intact). Admins always retain both methods and cannot be modified here, so an
// install can never be locked out of password and passkey sign-in at once.
func (s *Service) SetUserAuthMethods(userID int64, passwordEnabled, passkeyEnabled *bool) (*UserSummary, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	var role string
	if err := tx.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("load user: %w", err)
	}
	if role == RoleAdmin {
		return nil, ErrCannotModifyAdmin
	}

	if passwordEnabled != nil {
		if _, err := tx.Exec("UPDATE users SET password_enabled = ? WHERE id = ?", *passwordEnabled, userID); err != nil {
			return nil, fmt.Errorf("update password_enabled: %w", err)
		}
		if !*passwordEnabled {
			if _, err := tx.Exec("UPDATE users SET password_hash = '' WHERE id = ?", userID); err != nil {
				return nil, fmt.Errorf("clear password: %w", err)
			}
		}
	}

	if passkeyEnabled != nil {
		if _, err := tx.Exec("UPDATE users SET passkey_enabled = ? WHERE id = ?", *passkeyEnabled, userID); err != nil {
			return nil, fmt.Errorf("update passkey_enabled: %w", err)
		}
		if !*passkeyEnabled {
			if _, err := tx.Exec("DELETE FROM webauthn_credentials WHERE user_id = ?", userID); err != nil {
				return nil, fmt.Errorf("clear passkeys: %w", err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit auth methods: %w", err)
	}

	return s.userSummaryByID(userID)
}

// DeleteUser removes a user and all of their dependent records (devices,
// tokens, passkeys). It refuses to delete the acting admin's own account or the
// last remaining admin.
func (s *Service) DeleteUser(actorID, userID int64) error {
	s.policyMu.Lock()
	defer s.policyMu.Unlock()
	if actorID == userID {
		return ErrCannotDeleteSelf
	}

	tx, err := requestquota.Begin(s.db)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()

	var role string
	if err := tx.QueryRow("SELECT role FROM users WHERE id = ?", userID).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		}
		return fmt.Errorf("load user: %w", err)
	}

	if role == RoleAdmin {
		if err := protectOIDCRecovery(tx, userID); err != nil {
			return err
		}
		var adminCount int
		if err := tx.QueryRow("SELECT COUNT(*) FROM users WHERE role = ?", RoleAdmin).Scan(&adminCount); err != nil {
			return fmt.Errorf("count admins: %w", err)
		}
		if adminCount <= 1 {
			return ErrLastAdmin
		}
	}

	var permitted bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND role='admin')`, actorID).Scan(&permitted); err != nil {
		return fmt.Errorf("check deletion authority: %w", err)
	}
	if !permitted {
		return errDeleteUserForbidden
	}
	if err := prepareUserDeletion(tx, userID); err != nil {
		return err
	}

	// Clear references that lack ON DELETE CASCADE before removing the user.
	// Deleting the user then cascades passkeys and OAuth grants automatically.
	if _, err := tx.Exec("DELETE FROM refresh_tokens WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("delete refresh tokens: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM connect_tokens WHERE user_id = ? OR created_by = ?", userID, userID); err != nil {
		return fmt.Errorf("delete connect tokens: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM devices WHERE user_id = ?", userID); err != nil {
		return fmt.Errorf("delete devices: %w", err)
	}
	if _, err := tx.Exec("DELETE FROM users WHERE id = ?", userID); err != nil {
		return fmt.Errorf("delete user: %w", err)
	}

	if err = tx.Commit(); err != nil {
		return err
	}
	s.plexFlows.clear()
	s.clearPlexConsents()
	return nil
}

func (s *Service) userSummaryByID(userID int64) (*UserSummary, error) {
	var u UserSummary
	err := s.db.QueryRow(`
		SELECT
			u.id,
			u.username,
			u.role,
			u.created_at,
			u.password_hash != '' AS has_password,
			u.password_enabled,
			u.passkey_enabled,
			u.ai_shared_enabled,
			u.plex_email,
			(SELECT COUNT(*) FROM devices d WHERE d.user_id = u.id AND d.revoked_at IS NULL) AS device_count,
			EXISTS(
				SELECT 1 FROM connect_tokens ct
				WHERE ct.user_id = u.id AND ct.redeemed_at IS NULL AND ct.expires_at > ?
			) AS has_pending_invite,
			EXISTS(SELECT 1 FROM user_content_policies p WHERE p.user_id = u.id) AS child,
			EXISTS(SELECT 1 FROM oidc_identities oi WHERE oi.user_id=u.id)
		FROM users u
		WHERE u.id = ?
	`, time.Now(), userID).Scan(
		&u.ID, &u.Username, &u.Role, &u.CreatedAt,
		&u.HasPassword, &u.PasswordEnabled, &u.PasskeyEnabled, &u.AISharedEnabled, &u.PlexEmail,
		&u.DeviceCount, &u.HasPendingInvite, &u.Child, &u.SSOLinked,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("load user summary: %w", err)
	}
	u.PlexInvitedAt = s.plexInvitedAt(u.ID)
	u.Permissions = PermissionsForRole(u.Role)
	return &u, nil
}

func (s *Service) ValidateToken(tokenStr string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return s.jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}
	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return nil, errors.New("invalid token")
	}
	return claims, nil
}

// AuthenticateToken validates a bearer token and rehydrates its identity from
// the database so current role and device state are enforced for each request.
func (s *Service) AuthenticateToken(tokenStr string) (*Claims, *User, error) {
	claims, err := s.ValidateToken(tokenStr)
	if err != nil {
		return nil, nil, err
	}
	if len(claims.Audience) > 0 {
		return nil, nil, ErrInvalidCredentials
	}

	return s.authenticateClaims(claims)
}

// AuthenticateTokenForAudience validates an OAuth access token bound to a
// specific resource audience, then rehydrates its current user and device.
func (s *Service) AuthenticateTokenForAudience(tokenStr, audience string) (*Claims, *User, error) {
	claims, err := s.ValidateToken(tokenStr)
	if err != nil {
		return nil, nil, err
	}
	if audience == "" || !hasAudience(claims, audience) {
		return nil, nil, ErrInvalidCredentials
	}

	return s.authenticateClaims(claims)
}

func (s *Service) authenticateClaims(claims *Claims) (*Claims, *User, error) {
	user, err := s.getUserForAuth(claims.UserID)
	if err != nil {
		return nil, nil, err
	}

	if claims.DeviceID == "" {
		if err := s.requireLocalSignIn(user.ID); err != nil {
			return nil, nil, err
		}
	}
	if claims.DeviceID != "" {
		if err := s.requireActiveDevice(claims.DeviceID, claims.UserID); err != nil {
			return nil, nil, err
		}
	}

	withPerms := userWithPermissions(user)
	claims.Username = withPerms.Username
	claims.Role = withPerms.Role
	return claims, &withPerms, nil
}

// AuthorizeInteractiveToolCall re-checks the authoritative user, device, role,
// and (for an administrator-funded turn) shared-AI grant immediately before an
// interactive AI or MCP tool executes. A model turn can outlive the request's
// initial middleware check, so relying on its role snapshot would let a device
// revocation, role demotion, or grant revocation take effect one tool too late.
func (s *Service) AuthorizeInteractiveToolCall(
	ctx context.Context,
	userID int64,
	deviceID string,
	requireSharedAI bool,
) (string, error) {
	snapshot, err := s.authoritativeSession(ctx, userID, deviceID)
	if err != nil {
		return "", err
	}
	if snapshot.role != RoleAdmin && snapshot.role != RoleUser {
		return "", ErrInvalidCredentials
	}
	if requireSharedAI && !snapshot.sharedAIEnabled {
		return "", ErrSharedAIAccessRevoked
	}
	return snapshot.role, nil
}

// AuthorizePermission re-checks the current database role and device state for
// one already-authenticated request. It is intended for handlers that spend a
// meaningful amount of time awaiting an external provider before committing a
// credential or setting: middleware admission is not enough across that gap.
func (s *Service) AuthorizePermission(ctx context.Context, userID int64, deviceID string, permission Permission) error {
	snapshot, err := s.authoritativeSession(ctx, userID, deviceID)
	if err != nil {
		return err
	}
	if !HasPermission(snapshot.role, permission) {
		return ErrPermissionDenied
	}
	return nil
}

type authoritativeSessionSnapshot struct {
	role            string
	sharedAIEnabled bool
	lastSeenAt      sql.NullTime
	lastSeenValue   sql.NullString
}

func (s *Service) authoritativeSession(ctx context.Context, userID int64, deviceID string) (authoritativeSessionSnapshot, error) {
	if userID <= 0 || deviceID == "" {
		return authoritativeSessionSnapshot{}, ErrInvalidCredentials
	}

	var (
		snapshot  authoritativeSessionSnapshot
		revokedAt sql.NullTime
		permitted bool
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT u.role, u.ai_shared_enabled, d.revoked_at, d.last_seen_at, CAST(d.last_seen_at AS TEXT),
			(u.role = 'admin' OR d.auth_method = 'oidc' OR COALESCE((SELECT value FROM settings WHERE key = 'oidc_sso_only'), 'false') = 'false') AND (d.auth_method != 'plex' OR (COALESCE((SELECT value FROM settings WHERE key='plex_auth_enabled'),'false')='true' AND EXISTS(SELECT 1 FROM plex_identities p WHERE p.user_id=u.id AND p.plex_account_id=d.plex_account_id)))
		FROM users u
		JOIN devices d ON d.user_id = u.id
		WHERE u.id = ? AND d.id = ?
	`, userID, deviceID).Scan(&snapshot.role, &snapshot.sharedAIEnabled, &revokedAt, &snapshot.lastSeenAt, &snapshot.lastSeenValue, &permitted)
	if errors.Is(err, sql.ErrNoRows) {
		return authoritativeSessionSnapshot{}, ErrInvalidCredentials
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return authoritativeSessionSnapshot{}, ctxErr
		}
		return authoritativeSessionSnapshot{}, fmt.Errorf("%w: authorize session: %v", ErrAuthUnavailable, err)
	}
	if revokedAt.Valid {
		return authoritativeSessionSnapshot{}, ErrDeviceRevoked
	}
	if !permitted {
		return authoritativeSessionSnapshot{}, ErrDeviceRevoked
	}
	return snapshot, nil
}

func hasAudience(claims *Claims, audience string) bool {
	for _, aud := range claims.Audience {
		if aud == audience {
			return true
		}
	}
	return false
}

// accessTokenLifetime bounds the bearer JWT. It is deliberately long: every
// request re-authenticates the user and device against the database
// (authenticateClaims), so revocation and role changes take effect on the very
// next request regardless of this value — a short expiry added no security,
// only a hard dependency on the refresh round-trip firing like clockwork.
// The 2026-08-01 incident proved what that dependency costs: any client whose
// refresh transport hiccups died 15 minutes later with a perfectly valid
// session. Refresh remains the recovery path for restarts and long-idle
// clients; it just stops being a quarter-hourly single point of failure.
const accessTokenLifetime = 30 * 24 * time.Hour

// signAccessToken mints the bearer JWT. Signing failures are
// ErrAuthUnavailable: the credential was already accepted, so failing to mint
// its successor is a server fault, never a rejection.
func (s *Service) signAccessToken(user *User, deviceID string) (string, error) {
	now := time.Now()
	accessClaims := &Claims{
		UserID:   user.ID,
		Username: user.Username,
		Role:     user.Role,
		DeviceID: deviceID,
		// The explicit scope structurally bars access tokens from the legacy
		// refresh amnesty gate (which rejects any scoped token). The old gate
		// relied on access tokens being short-lived; now that they are not,
		// the discrimination must not depend on lifetime.
		Scope: "access",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(accessTokenLifetime)),
			IssuedAt:  jwt.NewNumericDate(now),
		},
	}
	accessToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims).SignedString(s.jwtSecret)
	if err != nil {
		return "", fmt.Errorf("%w: sign access token: %v", ErrAuthUnavailable, err)
	}
	return accessToken, nil
}

// newOpaqueRefreshToken mints a current-scheme refresh token: 32 random bytes
// behind a versioned prefix. The value is a pure bearer secret — nothing about
// the session is derivable from it, and only its SHA-256 hash is stored.
func newOpaqueRefreshToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate refresh token: %w", err)
	}
	return opaqueRefreshPrefix + hex.EncodeToString(b), nil
}

func (s *Service) generateTokens(user *User, deviceID string) (*TokenResponse, error) {
	response, err := s.issueTokens(s.db, user, deviceID)
	if err != nil {
		return nil, err
	}
	s.sweepLegacyRefreshTokens()
	return response, nil
}

func (s *Service) issueTokens(writer interface {
	Exec(string, ...any) (sql.Result, error)
}, user *User, deviceID string) (*TokenResponse, error) {
	accessToken, err := s.signAccessToken(user, deviceID)
	if err != nil {
		return nil, err
	}

	refreshToken, err := newOpaqueRefreshToken()
	if err != nil {
		return nil, err
	}

	// The INSERT must succeed before the token is handed out: an unstored
	// refresh token is a session that dies on its first refresh, silently.
	if _, err := writer.Exec(
		"INSERT INTO refresh_tokens (token_hash, device_id, user_id, expires_at) VALUES (?, ?, ?, ?)",
		hashToken(refreshToken), deviceID, user.ID, refreshNeverExpires,
	); err != nil {
		return nil, fmt.Errorf("store refresh token: %w", err)
	}

	return &TokenResponse{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		User:         userWithPermissions(user),
	}, nil
}

func (s *Service) sweepLegacyRefreshTokens() {
	// Opaque rows carry the far-future sentinel and never match.
	_, _ = s.db.Exec("DELETE FROM refresh_tokens WHERE expires_at < ?", time.Now())
	_, _ = s.db.Exec("DELETE FROM refresh_tokens WHERE superseded_at IS NOT NULL")
}

func userWithPermissions(user *User) User {
	out := *user
	out.Permissions = PermissionsForRole(user.Role)
	return out
}

// userSelect loads a user with the kids-account columns joined in: every
// authenticated request rehydrates the user through here, so the child
// flag rides along at no extra read and the discover, proxy, and request
// paths can branch on it without touching the database again.
const userSelect = `SELECT u.id, u.username, u.password_hash, u.role, u.password_enabled, u.passkey_enabled, u.plex_email, u.created_at,
		p.user_id IS NOT NULL, p.max_movie_rating, p.max_tv_rating, p.rating_region,
		EXISTS(SELECT 1 FROM oidc_identities oi WHERE oi.user_id=u.id)
	FROM users u LEFT JOIN user_content_policies p ON p.user_id = u.id`

func (s *Service) scanUser(row *sql.Row) (*User, error) {
	user, err := scanUserRecord(row)
	if err != nil {
		return nil, err
	}
	user.PlexInvitedAt = s.plexInvitedAt(user.ID)
	return user, nil
}

func scanUserRecord(row *sql.Row) (*User, error) {
	var (
		user                 User
		child                bool
		movieCap, tvCap, reg sql.NullString
	)
	err := row.Scan(&user.ID, &user.Username, &user.PasswordHash, &user.Role, &user.PasswordEnabled, &user.PasskeyEnabled, &user.PlexEmail, &user.CreatedAt,
		&child, &movieCap, &tvCap, &reg, &user.SSOLinked)
	if err != nil {
		return nil, err
	}
	if child {
		user.Child = true
		user.ContentLimits = &ContentLimits{MaxMovieRating: movieCap.String, MaxTVRating: tvCap.String, RatingRegion: reg.String}
	}
	return &user, nil
}

func (s *Service) getUserByUsername(username string) (*User, error) {
	return s.scanUser(s.db.QueryRow(userSelect+" WHERE u.username = ?", username))
}

func (s *Service) getUserByID(id int64) (*User, error) {
	return s.scanUser(s.db.QueryRow(userSelect+" WHERE u.id = ?", id))
}

func generateCode(length int) (string, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b)[:length], nil
}
