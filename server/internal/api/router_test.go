package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/windoze95/cantinarr-server/internal/auth"
	"github.com/windoze95/cantinarr-server/internal/config"
	"github.com/windoze95/cantinarr-server/internal/credentials"
	"github.com/windoze95/cantinarr-server/internal/db"
	"github.com/windoze95/cantinarr-server/internal/instance"
	"github.com/windoze95/cantinarr-server/internal/mediapath"
	"github.com/windoze95/cantinarr-server/internal/remediation"
	"github.com/windoze95/cantinarr-server/internal/secrets"
	"github.com/windoze95/cantinarr-server/internal/version"
)

func TestAppleAppSiteAssociationHandler(t *testing.T) {
	cfg := &config.Config{
		AppleAppIDs: []string{"TEAMID.codes.julian.cantinarr"},
	}
	req := httptest.NewRequest(http.MethodGet, "/.well-known/apple-app-site-association", nil)
	rec := httptest.NewRecorder()

	appleAppSiteAssociationHandler(cfg)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body map[string]map[string][]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	apps := body["webcredentials"]["apps"]
	if len(apps) != 1 || apps[0] != "TEAMID.codes.julian.cantinarr" {
		t.Fatalf("apps = %#v", apps)
	}
}

func TestAppleAppSiteAssociationHandlerNotConfigured(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/.well-known/apple-app-site-association", nil)
	rec := httptest.NewRecorder()

	appleAppSiteAssociationHandler(&config.Config{})(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestAndroidAssetLinksHandler(t *testing.T) {
	cfg := &config.Config{
		AndroidPackageName:      "codes.julian.cantinarr",
		AndroidCertFingerprints: []string{"AA:BB"},
	}
	req := httptest.NewRequest(http.MethodGet, "/.well-known/assetlinks.json", nil)
	rec := httptest.NewRecorder()

	androidAssetLinksHandler(cfg)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body []struct {
		Relation []string `json:"relation"`
		Target   struct {
			Namespace              string   `json:"namespace"`
			PackageName            string   `json:"package_name"`
			SHA256CertFingerprints []string `json:"sha256_cert_fingerprints"`
		} `json:"target"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if len(body) != 1 {
		t.Fatalf("len(body) = %d", len(body))
	}
	if len(body[0].Relation) != 1 ||
		body[0].Relation[0] != "delegate_permission/common.get_login_creds" {
		t.Fatalf("relation = %#v", body[0].Relation)
	}
	if body[0].Target.PackageName != "codes.julian.cantinarr" {
		t.Fatalf("package_name = %q", body[0].Target.PackageName)
	}
	if len(body[0].Target.SHA256CertFingerprints) != 1 ||
		body[0].Target.SHA256CertFingerprints[0] != "AA:BB" {
		t.Fatalf("fingerprints = %#v", body[0].Target.SHA256CertFingerprints)
	}
}

func TestConfigHandlerFiltersInstancesForNonAdmin(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	mainRadarr := createConfigInstance(t, store, "radarr", "Main Radarr", true)
	fourKRadarr := createConfigInstance(t, store, "radarr", "4K Radarr", false)
	mainSonarr := createConfigInstance(t, store, "sonarr", "Main Sonarr", true)
	if err := store.SetUserGrants(userID, map[string][]string{"sonarr": {mainSonarr.ID}}); err != nil {
		t.Fatal(err)
	}
	createConfigInstance(t, store, "sonarr", "Anime Sonarr", false)
	books := createConfigInstance(t, store, "chaptarr", "Books", false)
	createConfigInstance(t, store, "chaptarr", "Private Books", false)
	createConfigInstance(t, store, "sabnzbd", "Downloads", false)
	createConfigInstance(t, store, "tautulli", "Tautulli", false)
	createConfigInstance(t, store, "tracearr", "Tracearr", false)
	homeJellyfin := createConfigInstance(t, store, "jellyfin", "Home Jellyfin", false)
	createConfigInstance(t, store, "jellyfin", "Other Jellyfin", false)
	denEmby := createConfigInstance(t, store, "emby", "Den Emby", false)
	createConfigInstance(t, store, "emby", "Other Emby", false)
	cantinaPlex := createConfigInstance(t, store, "plex", "Cantina Plex", false)
	createConfigInstance(t, store, "plex", "Other Plex", false)

	if grants, e := store.ListUserGrants(userID); e != nil {
		t.Fatal(e)
	} else {
		grants["radarr"] = append(grants["radarr"], fourKRadarr.ID)
		if e = store.SetUserGrants(userID, grants); e != nil {
			t.Fatal(e)
		}
	}
	if err := store.SetUserDefault(userID, "radarr", fourKRadarr.ID); err != nil {
		t.Fatalf("pin radarr: %v", err)
	}
	if grants, e := store.ListUserGrants(userID); e != nil {
		t.Fatal(e)
	} else {
		grants["chaptarr"] = append(grants["chaptarr"], books.ID)
		if e = store.SetUserGrants(userID, grants); e != nil {
			t.Fatal(e)
		}
	}
	if err := store.SetUserDefault(userID, "chaptarr", books.ID); err != nil {
		t.Fatalf("grant chaptarr: %v", err)
	}
	// Media servers are grant-only: the granted one is listed so the app can
	// offer the account guide, the other never falls back into view.
	if err := store.SetUserGrants(userID, map[string][]string{"jellyfin": {homeJellyfin.ID}, "emby": {denEmby.ID}, "plex": {cantinaPlex.ID}}); err != nil {
		t.Fatalf("grant media servers: %v", err)
	}

	resp := requestConfig(t, store, creds, remediationSvc, &auth.Claims{
		UserID:   userID,
		Username: "alice",
		Role:     auth.RoleUser,
	})

	want := map[string]string{
		fourKRadarr.ID:  "radarr",
		mainSonarr.ID:   "sonarr",
		books.ID:        "chaptarr",
		homeJellyfin.ID: "jellyfin",
		denEmby.ID:      "emby",
		cantinaPlex.ID:  "plex",
	}
	if !resp.PlexAccessRequestable {
		t.Fatal("a server with a Plex instance must say Plex access can be asked for")
	}
	if len(resp.Instances) != len(want) {
		t.Fatalf("instances = %#v, want %d visible instances", resp.Instances, len(want))
	}
	for _, inst := range resp.Instances {
		if want[inst.ID] != inst.ServiceType {
			t.Fatalf("unexpected visible instance: %#v", inst)
		}
		if inst.ID == mainRadarr.ID {
			t.Fatal("non-admin should not see the non-pinned Radarr instance")
		}
		if (inst.ServiceType == "radarr" || inst.ServiceType == "sonarr" || inst.ServiceType == "chaptarr") && !inst.IsDefault {
			t.Fatalf("visible user instance should be marked default: %#v", inst)
		}
	}
	if !resp.Services["radarr"] || !resp.Services["sonarr"] || !resp.Services["chaptarr"] {
		t.Fatalf("services = %#v, want radarr/sonarr/chaptarr visible", resp.Services)
	}
}

// A user granted a sibling instance sees BOTH libraries, with is_default
// marking their effective default — which is how single-instance clients keep
// picking the right one.
func TestConfigHandlerListsGrantedInstancesForNonAdmin(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	mainRadarr := createConfigInstance(t, store, "radarr", "Movies", true)
	fourKRadarr := createConfigInstance(t, store, "radarr", "4K Movies", false)
	createConfigInstance(t, store, "radarr", "Kids Movies", false)
	mainSonarr := createConfigInstance(t, store, "sonarr", "Main Sonarr", true)
	if err := store.SetUserGrants(userID, map[string][]string{"sonarr": {mainSonarr.ID}}); err != nil {
		t.Fatal(err)
	}

	if err := store.SetUserGrants(userID, map[string][]string{
		"radarr": {mainRadarr.ID, fourKRadarr.ID},
	}); err != nil {
		t.Fatalf("grant radarr pair: %v", err)
	}

	resp := requestConfig(t, store, creds, remediationSvc, &auth.Claims{
		UserID:   userID,
		Username: "alice",
		Role:     auth.RoleUser,
	})

	byID := map[string]bool{}
	for _, inst := range resp.Instances {
		byID[inst.ID] = inst.IsDefault
	}
	if len(resp.Instances) != 3 {
		t.Fatalf("instances = %#v, want granted radarr pair + default sonarr", resp.Instances)
	}
	if isDefault, ok := byID[mainRadarr.ID]; !ok || !isDefault {
		t.Fatalf("granted global default should be visible and marked default: %#v", resp.Instances)
	}
	if isDefault, ok := byID[fourKRadarr.ID]; !ok || isDefault {
		t.Fatalf("granted sibling should be visible and NOT marked default: %#v", resp.Instances)
	}
	if isDefault, ok := byID[mainSonarr.ID]; !ok || !isDefault {
		t.Fatalf("untouched sonarr should stay the single effective default: %#v", resp.Instances)
	}

	// Pinning the sibling flips which visible instance carries is_default
	// without changing the visible set.
	if grants, e := store.ListUserGrants(userID); e != nil {
		t.Fatal(e)
	} else {
		grants["radarr"] = append(grants["radarr"], fourKRadarr.ID)
		if e = store.SetUserGrants(userID, grants); e != nil {
			t.Fatal(e)
		}
	}
	if err := store.SetUserDefault(userID, "radarr", fourKRadarr.ID); err != nil {
		t.Fatalf("pin 4K: %v", err)
	}
	resp = requestConfig(t, store, creds, remediationSvc, &auth.Claims{
		UserID:   userID,
		Username: "alice",
		Role:     auth.RoleUser,
	})
	defaults := map[string]bool{}
	for _, inst := range resp.Instances {
		defaults[inst.ID] = inst.IsDefault
	}
	if !defaults[fourKRadarr.ID] || defaults[mainRadarr.ID] {
		t.Fatalf("after pinning 4K, is_default should follow the pin: %#v", resp.Instances)
	}
}

func TestAdminPersonalRequestsAreSeparateFromNavigation(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	createConfigInstance(t, store, "chaptarr", "Global Books", true)
	personal := createConfigInstance(t, store, "chaptarr", "My Books", false)
	claims := &auth.Claims{UserID: userID, Username: "admin", Role: auth.RoleAdmin}
	check := func(assigned bool) {
		t.Helper()
		response := requestConfig(t, store, creds, remediationSvc, claims)
		if len(response.Instances) != 2 {
			t.Fatalf("admin navigation=%v", response.Instances)
		}
		for _, row := range response.Instances {
			want := assigned && row.ID == personal.ID
			if row.Assigned != want || row.RequestDefault != want {
				t.Fatalf("personal request routing=%+v, assigned=%v", row, assigned)
			}
		}
	}
	check(false)
	if err := store.ChangeAssignments(personal.ID, []int64{userID}, true); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := store.ChangeAssignments(personal.ID, []int64{userID}, false); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestConfigHandlerShowsAllInstancesForAdmin(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	createConfigInstance(t, store, "radarr", "Main Radarr", true)
	createConfigInstance(t, store, "radarr", "4K Radarr", false)
	createConfigInstance(t, store, "sonarr", "Main Sonarr", true)
	createConfigInstance(t, store, "chaptarr", "Books", false)
	createConfigInstance(t, store, "sabnzbd", "Downloads", false)
	createConfigInstance(t, store, "tautulli", "Tautulli", false)

	resp := requestConfig(t, store, creds, remediationSvc, &auth.Claims{
		UserID:   userID,
		Username: "admin",
		Role:     auth.RoleAdmin,
	})

	if len(resp.Instances) != 6 {
		t.Fatalf("instances = %#v, want all 6 instances", resp.Instances)
	}
}

// SEC-018: An unflagged Radarr/Sonarr fallback is still the requester's effective default.
func TestConfigHandlerMarksDeterministicFallbackAsEffectiveDefault(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	// Deliberately insert the lexically later siblings first and leave every
	// global default flag unset. ListAll's stable order and proxy authorization's
	// metadata-only fallback both select Alpha.
	createConfigInstance(t, store, "radarr", "Zulu Radarr", false)
	alphaRadarr := createConfigInstance(t, store, "radarr", "Alpha Radarr", false)
	createConfigInstance(t, store, "sonarr", "Zulu Sonarr", false)
	alphaSonarr := createConfigInstance(t, store, "sonarr", "Alpha Sonarr", false)
	if err := store.SetUserGrants(userID, map[string][]string{"radarr": {alphaRadarr.ID}, "sonarr": {alphaSonarr.ID}}); err != nil {
		t.Fatal(err)
	}

	resp := requestConfig(t, store, creds, remediationSvc, &auth.Claims{
		UserID: userID,
		Role:   auth.RoleUser,
	})
	want := map[string]string{
		alphaRadarr.ID: "radarr",
		alphaSonarr.ID: "sonarr",
	}
	if len(resp.Instances) != len(want) {
		t.Fatalf("instances = %#v, want exactly the two deterministic fallbacks", resp.Instances)
	}
	for _, inst := range resp.Instances {
		if want[inst.ID] != inst.ServiceType {
			t.Fatalf("unexpected fallback instance: %#v", inst)
		}
		if !inst.IsDefault {
			t.Fatalf("effective fallback must be marked default: %#v", inst)
		}
	}
}

// SEC-018: A defaults/grants lookup failure cannot expose global or hidden sibling metadata.
func TestConfigHandlerFailsClosedWhenUserDefaultsUnavailable(t *testing.T) {
	_, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	store := &failingConfigInstanceStore{
		defaultsErr: errors.New("database detail must stay private"),
	}
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, &auth.Claims{
		UserID: userID,
		Role:   auth.RoleUser,
	}))
	rec := httptest.NewRecorder()

	configHandler(&config.Config{}, store, creds, nil, remediationSvc, nil)(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusServiceUnavailable, rec.Body.String())
	}
	if store.listAllCalls != 0 {
		t.Fatalf("ListAll calls = %d, want 0 after defaults lookup failure", store.listAllCalls)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(store.defaultsErr.Error())) {
		t.Fatalf("config error leaked storage detail: %s", rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestConfigHandlerReportsMediaDownloadCapabilityWithoutExposingRoots(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	rootSentinel := t.TempDir()
	enabled := createConfigInstance(t, store, "radarr", "Mapped movies", true)
	enabled.MediaDownloadMode = instance.MediaDownloadModeMapped
	enabled.MediaPathMappings = []mediapath.Mapping{
		{ArrPath: "/movies", CantinarrPath: rootSentinel},
	}
	if err := store.Update(&enabled); err != nil {
		t.Fatalf("enable media downloads: %v", err)
	}
	disabled := createConfigInstance(t, store, "sonarr", "Unmapped TV", true)
	if err := store.SetUserGrants(userID, map[string][]string{"radarr": {enabled.ID}, "sonarr": {disabled.ID}}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, &auth.Claims{
		UserID: userID,
		Role:   auth.RoleUser,
	}))
	rec := httptest.NewRecorder()

	configHandler(&config.Config{MediaDownloadRoots: []string{rootSentinel}}, store, creds, nil, remediationSvc, nil)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response configHandlerResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if !response.Services["media_downloads"] {
		t.Fatalf("services = %#v, want media_downloads capability", response.Services)
	}
	capabilities := make(map[string]bool, len(response.Instances))
	for _, inst := range response.Instances {
		capabilities[inst.ID] = inst.MediaDownloads
	}
	if !capabilities[enabled.ID] || capabilities[disabled.ID] {
		t.Fatalf("instance media capabilities = %#v, want only %s enabled", capabilities, enabled.ID)
	}
	if strings.Contains(rec.Body.String(), rootSentinel) {
		t.Fatalf("config exposed media root: %s", rec.Body.String())
	}
}

// TestConfigHandlerAdvertisesVersionFloor pins the warn-only skew contract:
// min_app_version is always present and always a bare semver triple, so a
// malformed floor can never ship and silently break the app-side comparison.
func TestConfigHandlerAdvertisesVersionFloor(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, &auth.Claims{
		UserID: userID,
		Role:   auth.RoleUser,
	}))
	rec := httptest.NewRecorder()

	configHandler(&config.Config{}, store, creds, nil, remediationSvc, nil)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response configHandlerResponse
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if response.MinAppVersion != version.MinAppVersion {
		t.Fatalf("min_app_version = %q, want %q", response.MinAppVersion, version.MinAppVersion)
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(response.MinAppVersion) {
		t.Fatalf("min_app_version = %q, want a bare MAJOR.MINOR.PATCH triple", response.MinAppVersion)
	}
}

// SEC-018: requester and admin config responses expose only effective, non-secret configuration.
func TestConfigHandlerResponsesUseLeastPrivilegeSecretFreeShapes(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	instances := []instance.Instance{
		{
			ServiceType: "radarr", Name: "Main Radarr", IsDefault: true,
			URL: "https://main-radarr-url-secret.invalid", APIKey: "main-radarr-api-secret",
			Username: "main-radarr-user-secret", Password: "main-radarr-password-secret",
		},
		{
			ServiceType: "radarr", Name: "Pinned Radarr",
			URL: "https://pinned-radarr-url-secret.invalid", APIKey: "pinned-radarr-api-secret",
			Username: "pinned-radarr-user-secret", Password: "pinned-radarr-password-secret",
		},
		{
			ServiceType: "sonarr", Name: "Main Sonarr", IsDefault: true,
			URL: "https://main-sonarr-url-secret.invalid", APIKey: "main-sonarr-api-secret",
			Username: "main-sonarr-user-secret", Password: "main-sonarr-password-secret",
		},
		{
			ServiceType: "chaptarr", Name: "Granted Books",
			URL: "https://books-url-secret.invalid", APIKey: "books-api-secret",
			Username: "books-user-secret", Password: "books-password-secret",
		},
		{
			ServiceType: "chaptarr", Name: "Private Books",
			URL: "https://private-books-url-secret.invalid", APIKey: "private-books-api-secret",
			Username: "private-books-user-secret", Password: "private-books-password-secret",
		},
		{
			ServiceType: "qbittorrent", Name: "Admin Download Client",
			URL: "https://download-url-secret.invalid", APIKey: "download-api-secret",
			Username: "download-user-secret", Password: "download-password-secret",
		},
	}
	secretSentinels := make([]string, 0, len(instances)*4+len(credentials.AllKeys)+8)
	for i := range instances {
		if err := store.Create(&instances[i]); err != nil {
			t.Fatalf("create %s instance: %v", instances[i].ServiceType, err)
		}
		secretSentinels = append(secretSentinels,
			instances[i].URL,
			instances[i].APIKey,
			instances[i].Username,
			instances[i].Password,
		)
	}
	if grants, e := store.ListUserGrants(userID); e != nil {
		t.Fatal(e)
	} else {
		grants["radarr"] = append(grants["radarr"], instances[1].ID)
		if e = store.SetUserGrants(userID, grants); e != nil {
			t.Fatal(e)
		}
	}
	if err := store.SetUserGrants(userID, map[string][]string{"sonarr": {instances[2].ID}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserDefault(userID, "radarr", instances[1].ID); err != nil {
		t.Fatalf("pin requester Radarr: %v", err)
	}
	if grants, e := store.ListUserGrants(userID); e != nil {
		t.Fatal(e)
	} else {
		grants["chaptarr"] = append(grants["chaptarr"], instances[3].ID)
		if e = store.SetUserGrants(userID, grants); e != nil {
			t.Fatal(e)
		}
	}
	if err := store.SetUserDefault(userID, "chaptarr", instances[3].ID); err != nil {
		t.Fatalf("grant requester Chaptarr: %v", err)
	}
	webhookToken, err := store.WebhookToken(instances[1].ID)
	if err != nil {
		t.Fatalf("create webhook token: %v", err)
	}
	pendingWebhookToken, err := store.PrepareWebhookToken(instances[1].ID)
	if err != nil {
		t.Fatalf("prepare webhook token: %v", err)
	}
	secretSentinels = append(secretSentinels, webhookToken, pendingWebhookToken)

	for _, key := range credentials.AllKeys {
		value := "credential-secret-" + key
		if err := creds.SetCredential(key, value); err != nil {
			t.Fatalf("seed credential %s: %v", key, err)
		}
		secretSentinels = append(secretSentinels, value)
	}
	// A stored key alone is not a selection; pick the API-key provider
	// explicitly so services.ai reflects a configured install.
	if err := creds.SetAIConfig(credentials.AIProviderAnthropic, credentials.DefaultAIModel(credentials.AIProviderAnthropic)); err != nil {
		t.Fatalf("select AI provider: %v", err)
	}

	cfg := &config.Config{
		JWTSecret:         "config-jwt-secret",
		ServerName:        "Coverage Lab",
		ArrCallbackURL:    "https://config-public-url-secret.invalid",
		EncryptionKeyFile: "/config/encryption-key-path-secret",
		PushGatewayURL:    "https://config-push-gateway-secret.invalid",
		PushAPIKey:        "config-push-api-key-secret",
		PushEnrollToken:   "config-push-enroll-token-secret",
		CodexBin:          "/config/codex-bin-secret",
		CodexRuntimeDir:   "/config/codex-runtime-secret",
	}
	secretSentinels = append(secretSentinels,
		cfg.JWTSecret,
		cfg.ArrCallbackURL,
		cfg.EncryptionKeyFile,
		cfg.PushGatewayURL,
		cfg.PushAPIKey,
		cfg.PushEnrollToken,
		cfg.CodexBin,
		cfg.CodexRuntimeDir,
	)

	tests := []struct {
		name      string
		role      string
		instances map[string]string
	}{
		{
			name: "requester sees only effective defaults and grants",
			role: auth.RoleUser,
			instances: map[string]string{
				instances[1].ID: "radarr",
				instances[2].ID: "sonarr",
				instances[3].ID: "chaptarr",
			},
		},
		{
			name: "admin sees all instance metadata",
			role: auth.RoleAdmin,
			instances: map[string]string{
				instances[0].ID: "radarr",
				instances[1].ID: "radarr",
				instances[2].ID: "sonarr",
				instances[3].ID: "chaptarr",
				instances[4].ID: "chaptarr",
				instances[5].ID: "qbittorrent",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
			req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, &auth.Claims{
				UserID: userID,
				Role:   tt.role,
			}))
			rec := httptest.NewRecorder()
			configHandler(cfg, store, creds, nil, remediationSvc, nil)(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}

			raw := rec.Body.Bytes()
			for _, secret := range secretSentinels {
				if secret != "" && bytes.Contains(raw, []byte(secret)) {
					t.Fatalf("config response exposed sentinel %q: %s", secret, raw)
				}
			}
			if bytes.Contains(raw, []byte("enc:v1:")) {
				t.Fatalf("config response exposed an encrypted credential blob: %s", raw)
			}

			var payload map[string]json.RawMessage
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("decode config response: %v", err)
			}
			assertExactMapKeys(t, payload,
				"server_name", "version", "min_app_version", "services", "instances", "issues_enabled", "allow_reporting",
				"plex_access_requestable", "media_account_management", "media_user_import_explicit_linking", "media_library_availability", "admin_catalog_browsing", "metadata_languages", "metadata_language_tags", "hidden_discover_tabs", "apple_tv_remote", "tv_match_corrections", "tv_library_navigation", "request_quotas", "book_first_search", "requester_tagging", "instance_assignments", "initial_instance_setup", "downloads_activity", "downloads_user_scope", "cover_4k_badges",
				"radarr_request_destinations", "sonarr_request_destinations",
			)
			if string(payload["radarr_request_destinations"]) != "true" || string(payload["sonarr_request_destinations"]) != "true" {
				t.Fatal("missing request destination capabilities")
			}
			if string(payload["metadata_language_tags"]) != "true" || string(payload["metadata_languages"]) != `["en-US","fr-FR"]` {
				t.Fatal("missing metadata tag support or changed legacy language choices")
			}

			if string(payload["apple_tv_remote"]) != "false" {
				t.Fatal("unwired TV handler advertised support")
			}
			if string(payload["cover_4k_badges"]) != "false" {
				t.Fatal("4K badges on without an admin turning them on")
			}
			if string(payload["tv_library_navigation"]) != "true" {
				t.Fatal("missing TV library navigation capability")
			}
			if string(payload["admin_catalog_browsing"]) != "true" {
				t.Fatal("missing admin catalog capability")
			}
			if string(payload["media_user_import_explicit_linking"]) != "true" {
				t.Fatal("missing explicit media-user linking capability")
			}
			var services map[string]bool
			if err := json.Unmarshal(payload["services"], &services); err != nil {
				t.Fatalf("decode services: %v", err)
			}
			assertExactMapKeys(t, services, "radarr", "sonarr", "chaptarr", "lidarr", "media_downloads", "ai", "tmdb", "trakt")
			for _, serviceType := range []string{"radarr", "sonarr", "chaptarr", "ai", "tmdb", "trakt"} {
				if !services[serviceType] {
					t.Errorf("services[%q] = false, want true", serviceType)
				}
			}
			if services["media_downloads"] {
				t.Error("services[\"media_downloads\"] = true with no configured roots")
			}

			var gotInstances []map[string]json.RawMessage
			if err := json.Unmarshal(payload["instances"], &gotInstances); err != nil {
				t.Fatalf("decode instances: %v", err)
			}
			if len(gotInstances) != len(tt.instances) {
				t.Fatalf("instances = %s, want %d entries", payload["instances"], len(tt.instances))
			}
			seen := make(map[string]bool, len(gotInstances))
			for _, got := range gotInstances {
				assertExactMapKeys(t, got, "id", "service_type", "name", "is_default", "media_downloads", "assigned", "request_default")
				var id, serviceType string
				if err := json.Unmarshal(got["id"], &id); err != nil {
					t.Fatalf("decode instance id: %v", err)
				}
				if err := json.Unmarshal(got["service_type"], &serviceType); err != nil {
					t.Fatalf("decode instance service type: %v", err)
				}
				wantServiceType, ok := tt.instances[id]
				if !ok || wantServiceType != serviceType {
					t.Errorf("unexpected config instance id=%q service_type=%q", id, serviceType)
				}
				if seen[id] {
					t.Errorf("config instance id=%q appeared more than once", id)
				}
				seen[id] = true
			}
		})
	}
}

func assertExactMapKeys[V any](t *testing.T, got map[string]V, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("JSON keys = %#v, want exactly %v", got, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Fatalf("JSON keys = %#v, missing %q", got, key)
		}
	}
}

type configHandlerResponse struct {
	MinAppVersion         string          `json:"min_app_version"`
	Services              map[string]bool `json:"services"`
	PlexAccessRequestable bool            `json:"plex_access_requestable"`
	Instances             []struct {
		ID             string `json:"id"`
		ServiceType    string `json:"service_type"`
		Name           string `json:"name"`
		IsDefault      bool   `json:"is_default"`
		Assigned       bool   `json:"assigned"`
		RequestDefault bool   `json:"request_default"`
		MediaDownloads bool   `json:"media_downloads"`
	} `json:"instances"`
}

type failingConfigInstanceStore struct {
	defaultsErr  error
	listAllCalls int
}

func (s *failingConfigInstanceStore) HasConfiguredInstances() (bool, error) {
	return true, nil
}

func (s *failingConfigInstanceStore) ListUserDefaults(int64) (map[string]string, error) {
	return nil, s.defaultsErr
}

func (s *failingConfigInstanceStore) VisibleInstanceIDs(int64, string) ([]string, error) {
	return nil, s.defaultsErr
}

func (s *failingConfigInstanceStore) AssignedDefaultInstanceID(userID int64, serviceType string) (string, error) {
	return s.EffectiveDefaultInstanceID(userID, serviceType)
}

func (s *failingConfigInstanceStore) EffectiveDefaultInstanceID(int64, string) (string, error) {
	return "", s.defaultsErr
}

func (s *failingConfigInstanceStore) ListAll() ([]instance.Instance, error) {
	s.listAllCalls++
	return []instance.Instance{{
		ID:          "hidden-radarr",
		ServiceType: "radarr",
		Name:        "Hidden sibling",
		IsDefault:   true,
	}}, nil
}

func newConfigHandlerTestState(t *testing.T) (*instance.Store, *credentials.Registry, *remediation.Service, int64) {
	t.Helper()
	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	cipher, err := secrets.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	store := instance.NewStore(database, cipher)
	creds := credentials.NewRegistry(database, cipher)
	remediationSvc := remediation.NewService(database, nil, nil, nil)

	res, err := database.Exec(
		"INSERT INTO users (username, password_hash, role) VALUES (?, '', ?)",
		"alice",
		auth.RoleUser,
	)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	userID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("LastInsertId: %v", err)
	}
	return store, creds, remediationSvc, userID
}

func createConfigInstance(t *testing.T, store *instance.Store, serviceType, name string, isDefault bool) instance.Instance {
	t.Helper()
	inst := instance.Instance{
		ServiceType: serviceType,
		Name:        name,
		URL:         "http://localhost",
		APIKey:      "key",
		IsDefault:   isDefault,
	}
	if err := store.Create(&inst); err != nil {
		t.Fatalf("create %s instance: %v", serviceType, err)
	}
	return inst
}

func requestConfig(
	t *testing.T,
	store *instance.Store,
	creds *credentials.Registry,
	remediationSvc *remediation.Service,
	claims *auth.Claims,
) configHandlerResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req = req.WithContext(context.WithValue(req.Context(), auth.ClaimsKey, claims))
	rec := httptest.NewRecorder()

	configHandler(&config.Config{}, store, creds, nil, remediationSvc, nil)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp configHandlerResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	return resp
}

// A user with no Plex grant still learns that a Plex server exists — the
// guide offers "share your Plex email" on that alone — and learns nothing
// else about it. A server without Plex says so.
func TestConfigHandlerPlexAccessRequestable(t *testing.T) {
	store, creds, remediationSvc, userID := newConfigHandlerTestState(t)
	claims := &auth.Claims{UserID: userID, Username: "alice", Role: auth.RoleUser}
	if resp := requestConfig(t, store, creds, remediationSvc, claims); resp.PlexAccessRequestable {
		t.Fatal("no Plex instance, yet requestable")
	}
	plex := createConfigInstance(t, store, "plex", "Cantina Plex", false)
	resp := requestConfig(t, store, creds, remediationSvc, claims)
	if !resp.PlexAccessRequestable {
		t.Fatal("a Plex instance exists, yet not requestable")
	}
	for _, inst := range resp.Instances {
		if inst.ID == plex.ID {
			t.Fatal("an ungranted Plex instance was listed")
		}
	}
}
