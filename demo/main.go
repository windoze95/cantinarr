// main.go — router assembly, auth middleware, landing page, and process
// startup for the Cantinarr demo server (demo.cantinarr.com).
package main

import (
	"context"
	_ "embed"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
)

const demoPort = 8484

// demoListenPort is the port the process binds: DEMO_PORT when set (so several
// local copies can run side by side while developing), else demoPort. The
// deployed demo never sets it.
func demoListenPort() int {
	if v := os.Getenv("DEMO_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return demoPort
}

// demoServerURL is the advertised base URL (DEMO_SERVER_URL env; production
// sets https://demo.cantinarr.com). Read once at startup, before the router
// serves traffic.
var demoServerURL = fmt.Sprintf("http://localhost:%d", demoPort)

//go:embed assets/landing.html
var demoLandingTemplate string

//go:embed assets/logo.png
var demoLogo []byte

//go:embed assets/lockup.svg
var demoLockup []byte

//go:embed assets/favicon.png
var demoFavicon []byte

//go:embed assets/fonts/schibsted-var.woff2
var demoFont []byte

//go:embed assets/fonts/SchibstedGrotesk-OFL.txt
var demoFontLicense []byte

// demoLandingRendered is the landing page with DEMO_SERVER_URL substituted.
var demoLandingRendered string

func main() {
	addr := fmt.Sprintf(":%d", demoListenPort())
	var listener net.Listener
	if len(os.Args) == 2 && os.Args[1] == "--smoke-local" {
		var err error
		listener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			log.Fatal(err)
		}
		defer listener.Close()
		addr = listener.Addr().String()
		demoServerURL = "http://" + addr
	} else if v := os.Getenv("DEMO_SERVER_URL"); v != "" {
		demoServerURL = v
	} else {
		demoServerURL = fmt.Sprintf("http://localhost:%d", demoListenPort())
	}
	demoLandingRendered = strings.NewReplacer(
		"__DEMO_SERVER_URL_QUERY__", url.QueryEscape(demoServerURL),
		"__DEMO_SERVER_URL__", html.EscapeString(demoServerURL),
	).Replace(demoLandingTemplate)

	wsStartHub()
	startSimulations()

	r := buildRouter()

	if listener != nil {
		fmt.Println(demoServerURL) // The smoke launcher reads this child's bound origin.
		log.Fatal(http.Serve(listener, r))
	}
	log.Printf("Cantinarr Demo Server starting on %s", addr)
	log.Printf("  Admin login: admin / demo")
	log.Printf("  User login:  user / demo")
	log.Printf("  Demo connect link: cantinarr://connect?token=%s&server=%s",
		demoConnectTokenStr, url.QueryEscape(demoServerURL))
	if err := http.ListenAndServe(addr, r); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}

// startSimulations starts queue snapshots and checks for newly aired followed
// episodes. Request and book download simulations still start on demand.
func startSimulations() {
	dlStartDownloadsTicker()
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for now := range ticker.C {
			demoSweepFollows(now)
		}
	}()
}

func buildRouter() chi.Router {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	// Permissive CORS — deliberate divergence from the real server (which
	// ships none) so browser-hosted app builds can point at the demo.
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type", "X-Api-Key"},
		ExposedHeaders: []string{"Link"},
		MaxAge:         300,
	}))

	r.Get("/static/logo.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(demoLogo)
	})
	r.Get("/static/lockup.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(demoLockup)
	})
	r.Get("/static/favicon.png", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(demoFavicon)
	})
	r.Get("/static/fonts/schibsted-var.woff2", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Type", "font/woff2")
		_, _ = w.Write(demoFont)
	})
	r.Get("/static/fonts/SchibstedGrotesk-OFL.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(demoFontLicense)
	})
	registerDownloadActivityArtwork(r)

	r.Route("/api", func(r chi.Router) {
		r.Use(middleware.SetHeader("Content-Type", "application/json"))

		// Endpoints with their own auth transport (or none).
		registerSeerrCompat(r) // /v1/* — X-Api-Key auth, no user session
		registerWS(r)          // GET /ws — subprotocol auth
		r.Put("/devices/push-registration/subscription", notifMaintainBinding)
		r.Post("/devices/push-registration/confirm", notifMaintainBinding)
		r.Delete("/devices/push-registration/binding", notifMaintainBinding)
		r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		})
		registerAuth(r)        // /auth/* — public + its own requireAuth subgroup
		registerSSOPublic(r)   // /auth/oidc/*, /auth/plex/* — the public flow halves
		registerArrWebhooks(r) // /webhooks/arr/{id} — Basic auth, no session
		registerMediaFiles(r)  // /media-files/* — applies requireAuth itself so
		// the self-authorizing GET|HEAD /media-files/download/{ticket} stays public.

		// Everything else requires a session. Domain register functions
		// receive this authenticated router and gate admin surfaces
		// themselves with requireAdmin (see contract.md for mount rules).
		r.Group(func(r chi.Router) {
			r.Use(requireAuth)
			registerConfig(r)
			registerSeerrAdmin(r)
			registerSSO(r)
			registerAdminSettings(r)
			registerUsersAdmin(r)
			registerContentPolicy(r)
			registerExternalAddress(r)
			registerMediaAccess(r)
			registerDemoAvailability(r)
			r.Post("/metadata/presentation", demoPresentationHandler)
			registerMediaApps(r)
			registerNotifications(r)
			registerRequests(r)
			registerRequestsAdmin(r)
			registerRequestQuotas(r)
			registerDelivery(r)
			registerTVMatches(r)
			registerBooks(r)
			registerBookDiscovery(r)
			registerHardcover(r)
			registerMusic(r)
			registerMusicDiscovery(r)
			registerDiscover(r)
			registerTrakt(r)
			registerAI(r)
			registerAIAdmin(r)
			registerIssues(r)
			registerRemediation(r)
			registerProposals(r)
			registerInstances(r)
			registerDownloads(r)
			registerTdarr(r)
			registerWatchHistory(r)
		})
	})

	// Landing page: any unmatched non-API GET serves the reviewer HTML.
	// Unmatched API paths (and non-GETs) get the standard JSON 404.
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && !strings.HasPrefix(req.URL.Path, "/api") {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(demoLandingRendered))
			return
		}
		writeErr(w, http.StatusNotFound, "not found")
	})

	return r
}

// ─── Auth middleware & context ──────────────────────────

type ctxUserKey struct{}
type ctxDeviceKey struct{}

// requireAuth validates the Bearer access JWT and stores the *DemoUser in the
// request context (read it back with userFrom). All error bodies are JSON —
// deliberate divergence from the real server's text/plain http.Error sites.
func requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if header == "" {
			writeErr(w, http.StatusUnauthorized, "missing authorization header")
			return
		}
		if !strings.HasPrefix(header, "Bearer ") {
			if u := demoSmokeUser(r); u != nil {
				w.Header().Set("Cache-Control", "no-store")
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxUserKey{}, u)))
				return
			}
			writeErr(w, http.StatusUnauthorized, "invalid authorization format")
			return
		}
		claims, err := parseAccessClaims(strings.TrimPrefix(header, "Bearer "))
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		// Revoking a device kills its live access tokens immediately.
		if claims.DeviceID != "" && deviceRevoked(claims.DeviceID) {
			writeErr(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		u := userByID(claims.UserID)
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		ctx := context.WithValue(r.Context(), ctxUserKey{}, u)
		ctx = context.WithValue(ctx, ctxDeviceKey{}, claims.DeviceID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// The public smoke uses seed passwords without issuing a session, creating a
// device, or updating last-seen. Only these exact, audited reads accept Basic.
func demoSmokeUser(r *http.Request) *DemoUser {
	if r.Method != http.MethodGet || r.URL.RawQuery != "" {
		return nil
	}
	switch r.URL.Path {
	case "/api/auth/me", "/api/config", "/api/requests", "/api/admin/requests/history":
	default:
		return nil
	}
	name, password, ok := r.BasicAuth()
	if !ok || (name != "admin" && name != "user") || password != "demo" {
		return nil
	}
	return authPasswordUser(name, password)
}

// requireAdmin gates a route on the admin role. Mount it AFTER requireAuth
// (e.g. r.With(requireAdmin).Get(...)).
func requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := userFrom(r)
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if u.Role != roleAdmin {
			writeErr(w, http.StatusForbidden, "permission denied")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// userFrom returns the authenticated *DemoUser placed in the context by
// requireAuth; nil on unauthenticated requests.
func userFrom(r *http.Request) *DemoUser {
	u, _ := r.Context().Value(ctxUserKey{}).(*DemoUser)
	return u
}
