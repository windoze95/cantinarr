package proxy

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/windoze95/cantinarr-server/internal/chaptarr"
	"github.com/windoze95/cantinarr-server/internal/contentpolicy"
	"github.com/windoze95/cantinarr-server/internal/httpx"
	"github.com/windoze95/cantinarr-server/internal/instance"
)

type Handler struct {
	store       *instance.Store
	releaseRefs manualReleaseReferences
	// contentPolicy is the kids-account service; a child's Radarr/Sonarr
	// reads are cut to what the account may see (contentgate.go).
	contentPolicy *contentpolicy.Service
}

func NewHandler(store *instance.Store) *Handler {
	return &Handler{store: store}
}

// InstanceProxy proxies requests to a specific service instance by ID.
func (h *Handler) InstanceProxy() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// CONNECT is a tunnel protocol, while TRACE/TRACK can reflect the stored
		// upstream API key injected by this proxy. None is an ordinary arr API
		// method. Reject them before even resolving the instance so the all-callers
		// credential and body-inspection boundary cannot be bypassed.
		if isUnsafeProxyMethod(r.Method) {
			w.Header().Set("Content-Type", "application/json")
			enforcePrivateProxyCachePolicy(w.Header())
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = io.WriteString(w, `{"error":"proxy method is not supported"}`)
			return
		}

		instanceID := chi.URLParam(r, "instanceID")
		if instanceID == "" {
			http.Error(w, `{"error":"instance ID required"}`, http.StatusBadRequest)
			return
		}

		inst, err := h.store.Get(instanceID)
		if err != nil {
			http.Error(w, `{"error":"failed to get instance"}`, http.StatusInternalServerError)
			return
		}
		if inst == nil {
			http.Error(w, `{"error":"instance not found"}`, http.StatusNotFound)
			return
		}
		if inst.ServiceType == "tdarr" {
			http.Error(w, `{"error":"Tdarr is available through its read-only monitoring routes"}`, http.StatusForbidden)
			return
		}

		target, err := url.Parse(inst.URL)
		if err != nil {
			http.Error(w, `{"error":"invalid instance URL"}`, http.StatusInternalServerError)
			return
		}
		if target.User != nil || target.RawQuery != "" || target.Fragment != "" {
			http.Error(w, `{"error":"invalid instance URL"}`, http.StatusInternalServerError)
			return
		}

		// A kids account's reads are gated by the record's own certification;
		// a policy that cannot be read or ranked is answered like any other
		// transient fault rather than let through.
		gate, err := h.childGate(r, inst.ServiceType)
		if err != nil {
			log.Printf("instance proxy: content policy unavailable: %v", err)
			http.Error(w, `{"error":"temporarily unavailable, retry shortly"}`, http.StatusServiceUnavailable)
			return
		}

		h.proxyRequest(w, r, target, inst, gate)
	}
}

func isUnsafeProxyMethod(method string) bool {
	return strings.EqualFold(method, http.MethodConnect) ||
		strings.EqualFold(method, http.MethodTrace) ||
		strings.EqualFold(method, "TRACK")
}

// This deliberately ends in "Token": the credential-name classifier in older
// supported proxies strips this header from BOTH upstream requests and
// responses. An upstream cannot echo the challenge or supply its own proof.
const bookArtworkProofHeader = "X-Cantinarr-Book-Artwork-Token"

func validBookArtworkProof(values []string) string {
	if len(values) != 1 || len(values[0]) != 32 {
		return ""
	}
	for _, r := range values[0] {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return ""
		}
	}
	return values[0]
}

func (h *Handler) proxyRequest(w http.ResponseWriter, r *http.Request, target *url.URL, inst *instance.Instance, gate *arrGate) {
	stripPrefix := "/api/instances/" + inst.ID
	var protectReleaseGUIDs func(any) error
	if scope, ok := manualReleaseScopeFor(r, inst); ok {
		switch r.Method {
		case http.MethodGet:
			protectReleaseGUIDs = func(value any) error { return h.releaseRefs.protectSearch(scope, value) }
		case http.MethodPost:
			// Only the outbound request may contain the restored indexer credential.
			r = r.Clone(r.Context())
			if !h.releaseRefs.prepareGrab(w, r, scope) {
				return
			}
		}
	}
	proxy := &httputil.ReverseProxy{
		Transport: transportForInstance(inst.ServiceType),
		Rewrite: func(proxyRequest *httputil.ProxyRequest) {
			req := proxyRequest.Out
			// The inbound Cantinarr session and every credential-like client header
			// terminate at this trust boundary. Only the instance's own API key is
			// added after stripping; a user's bearer JWT/cookies must never reach an
			// administrator-configured upstream host. Rewrite runs after Go removes
			// hop-by-hop and Connection-nominated headers, so a client cannot arrange
			// for those removals to discard the upstream credentials added below.
			for name := range req.Header {
				if isSensitiveQueryName(name) || isClientCookieHeader(name) || isClientForwardingHeader(name) || isClientRoutingMetadataHeader(name) || isClientIdentityCredentialHeader(name) {
					req.Header.Del(name)
				}
			}
			// ReverseProxy intentionally re-adds requested upgrade headers before
			// Rewrite runs. Cantinarr cannot inspect bytes after a 101 switch, so no
			// client (including an admin) may turn this HTTP proxy into an arbitrary
			// bidirectional tunnel.
			req.Header.Del("Connection")
			req.Header.Del("Upgrade")
			req.Header.Del("HTTP2-Settings")
			// Client trailers arrive only after the outbound body has been read, so
			// deleting their declaration is not enough. Remove the trailer map as
			// well, and do not advertise trailer support to the upstream.
			req.Header.Del("Trailer")
			req.Header.Del("Te")
			req.Trailer = nil
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.URL.Path = joinURLPath(target.Path, strings.TrimPrefix(req.URL.Path, stripPrefix))
			req.URL.RawPath = ""
			req.Host = target.Host
			req.Header.Set("X-Api-Key", inst.APIKey)
			// JSON responses must be inspectable before they reach a client. Ask
			// the arr for an identity representation so a compressed body cannot
			// bypass the response sanitizer.
			req.Header.Set("Accept-Encoding", "identity")
			if gate != nil {
				gate.forceIncludes(req)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			remapUpstreamRedirect(resp, target, stripPrefix)
			transforms := proxyJSONTransforms{filterContent: gate.transformFor(resp)}
			proof := ""
			artworkChecked := false
			if inst.ServiceType == "chaptarr" {
				proof = validBookArtworkProof(r.Header.Values(bookArtworkProofHeader))
				// Verify against the configured instance host before the
				// credential scrubber removes evidence of a signed URL.
				policy := chaptarr.NewArtworkPolicy(target.String())
				transforms.protectBookArtwork = func(value any) {
					policy.SanitizeArtworkJSON(value)
					artworkChecked = true
				}
			}
			if resp.StatusCode == http.StatusOK {
				transforms.protectReleaseGUIDs = protectReleaseGUIDs
			}
			if err := sanitizeProxyTransportResponseWith(resp, transforms); err != nil {
				return err
			}
			// Sanitization strips any upstream proof. Add our own only if
			// this particular successful JSON response actually passed the
			// artwork transform (not redirects/non-JSON/blocked responses).
			if artworkChecked && proof != "" && (resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated) {
				resp.Header.Set(bookArtworkProofHeader, proof)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			// ModifyResponse errors are intentionally opaque: an upstream parse
			// error must never reflect the response body (and any embedded secret)
			// back to the client or into the default ReverseProxy error log. Known
			// sanitizer sentinels carry no upstream content, so those (and only
			// those) are logged — a rejection like the size cap was previously
			// indistinguishable from any other 502 (#483).
			if reason := sanitizeFailureReason(err); reason != "" {
				log.Printf("instance proxy: %s %s: %s", r.Method, r.URL.Path, reason)
			}
			sanitizeResponseHeaders(w.Header())
			w.Header().Set("Content-Type", "application/json")
			enforcePrivateProxyCachePolicy(w.Header())
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"unsafe upstream response"}`))
		},
	}
	// The /api router pre-sets Content-Type: application/json on every
	// response, and ReverseProxy appends the upstream's header rather than
	// replacing it. Browsers merge the duplicates into a value Flutter web
	// can't parse as JSON, so drop the default and let the upstream header
	// through verbatim.
	w.Header().Del("Content-Type")
	proxy.ServeHTTP(w, r)
}

// remapUpstreamRedirect rewrites a 3xx Location back onto the instance proxy
// route (/api/instances/{id}/...) so clients follow redirects through
// Cantinarr — the upstream origin (e.g. http://radarr:7878) may be resolvable
// only by the server, and a root-relative Location would resolve against the
// Cantinarr origin without the proxy prefix. A redirect that leaves the
// instance URL's origin (or escapes its base path) cannot be served through
// the proxy, so it is replaced with a diagnosable 502 instead of handing
// clients an address they cannot reach.
func remapUpstreamRedirect(resp *http.Response, target *url.URL, stripPrefix string) {
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return
	}
	location := strings.TrimSpace(resp.Header.Get("Location"))
	if location == "" {
		return
	}
	parsed, err := url.Parse(location)
	if err != nil {
		replaceWithOffOriginRedirectError(resp)
		return
	}
	if resp.Request == nil || resp.Request.URL == nil {
		replaceWithOffOriginRedirectError(resp)
		return
	}
	absolute := resp.Request.URL.ResolveReference(parsed)
	if !strings.EqualFold(absolute.Scheme, target.Scheme) || !strings.EqualFold(absolute.Host, target.Host) {
		replaceWithOffOriginRedirectError(resp)
		return
	}
	basePath := strings.TrimRight(target.Path, "/")
	if basePath != "" && !strings.HasPrefix(absolute.Path, basePath) {
		replaceWithOffOriginRedirectError(resp)
		return
	}
	mapped := *absolute
	mapped.Scheme = ""
	mapped.Host = ""
	mapped.User = nil
	mapped.Path = joinURLPath(stripPrefix, strings.TrimPrefix(absolute.Path, basePath))
	mapped.RawPath = ""
	resp.Header.Set("Location", mapped.String())
	// Redirect bodies are decoration (clients act on Location) and typically
	// embed the upstream origin — the very thing the remap keeps private.
	if resp.Body != nil {
		resp.Body.Close()
	}
	resp.Body = http.NoBody
	resp.ContentLength = 0
	resp.TransferEncoding = nil
	resp.Header.Del("Content-Type")
	resp.Header.Set("Content-Length", "0")
}

// replaceWithOffOriginRedirectError swaps an unfollowable redirect for a 502
// the client can act on. The message deliberately omits the redirect target:
// naming another host would hand arr:browse users the very topology detail
// the proxy exists to contain, and admins can reproduce the redirect with the
// instance connection test.
func replaceWithOffOriginRedirectError(resp *http.Response) {
	if resp.Body != nil {
		resp.Body.Close()
	}
	const body = `{"error":"upstream redirected outside the instance URL origin; check the instance URL, its URL base, and any proxy in front of it"}`
	resp.StatusCode = http.StatusBadGateway
	resp.Status = http.StatusText(http.StatusBadGateway)
	resp.Header = http.Header{"Content-Type": []string{"application/json"}}
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	resp.Body = io.NopCloser(strings.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.TransferEncoding = nil
}

// sanitizeProxyTransportResponse applies the content scrubber and then removes
// response trailers. Transport populates Response.Trailer only after Body reaches
// EOF, so the body wrapper clears it after every read as well as at Close.
func sanitizeProxyTransportResponse(resp *http.Response) error {
	return sanitizeProxyTransportResponseWith(resp, proxyJSONTransforms{})
}

// A single record the content gate hides is answered as not found rather
// than as a proxy failure.
func sanitizeProxyTransportResponseWith(resp *http.Response, transforms proxyJSONTransforms) error {
	if resp.StatusCode == http.StatusSwitchingProtocols {
		sanitizeResponseHeaders(resp.Header)
		return errUnsanitizableUpgrade
	}
	if err := sanitizeProxyResponseWith(resp, transforms); err != nil {
		if errors.Is(err, errContentPolicyBlocked) {
			replaceWithHiddenRecord(resp)
			return nil
		}
		return err
	}

	resp.Header.Del("Trailer")
	resp.Trailer = nil
	if resp.Body != nil && resp.Body != http.NoBody {
		resp.Body = &trailerDroppingResponseBody{ReadCloser: resp.Body, response: resp}
	}
	return nil
}

type trailerDroppingResponseBody struct {
	io.ReadCloser
	response *http.Response
}

func (b *trailerDroppingResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.response.Trailer = nil
	return n, err
}

func (b *trailerDroppingResponseBody) Close() error {
	err := b.ReadCloser.Close()
	b.response.Trailer = nil
	return err
}

func joinURLPath(base, path string) string {
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(path, "/")
}

// isClientCookieHeader matches every cookie-family request header. The shared
// sensitive-name rule catches "Cookie" but not spellings like "Cookie2", which
// still carry a client session that must not reach an upstream arr.
func isClientCookieHeader(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(name, "cookie") || name == "set-cookie"
}

func isClientForwardingHeader(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "forwarded" || name == "x-forwarded" || strings.HasPrefix(name, "x-forwarded-") {
		return true
	}
	switch name {
	case "cf-connecting-ip",
		"client-ip",
		"fastly-client-ip",
		"fly-client-ip",
		"true-client-ip",
		"via",
		"x-cluster-client-ip",
		"x-envoy-external-address",
		"x-original-forwarded-for",
		"x-real-ip":
		return true
	default:
		return false
	}
}

func isClientRoutingMetadataHeader(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(name, "x-original-") || strings.HasPrefix(name, "x-rewrite-") || strings.HasPrefix(name, "sec-websocket-") {
		return true
	}
	switch name {
	case "origin",
		"referer",
		"x-envoy-original-path",
		"x-http-method",
		"x-http-method-override",
		"x-method-override",
		"x-override-method":
		return true
	default:
		return false
	}
}

// Identity-aware reverse proxies inject signed assertions and identity
// metadata after the public client connection is authenticated. Those values
// belong to Cantinarr's trust boundary and must not be forwarded to an arr,
// even when their header names do not use a generic token/credential suffix.
func isClientIdentityCredentialHeader(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if strings.HasPrefix(name, "cf-access-") ||
		strings.HasPrefix(name, "remote-") ||
		strings.HasPrefix(name, "ssl-client-") ||
		strings.HasPrefix(name, "ssl_client_") ||
		strings.HasPrefix(name, "x-amzn-oidc-") ||
		strings.HasPrefix(name, "x-auth-") ||
		strings.HasPrefix(name, "x-auth-request-") ||
		strings.HasPrefix(name, "x-authenticated-") ||
		strings.HasPrefix(name, "x-authentik-") ||
		strings.HasPrefix(name, "x-client-cert-") ||
		strings.HasPrefix(name, "x-envoy-peer-metadata") ||
		strings.HasPrefix(name, "x-goog-authenticated-user-") ||
		strings.HasPrefix(name, "x-goog-iap-") ||
		strings.HasPrefix(name, "x-identity-") ||
		strings.HasPrefix(name, "x-keycloak-") ||
		strings.HasPrefix(name, "x-ms-client-principal") ||
		strings.HasPrefix(name, "x-ms-token-aad-") ||
		strings.HasPrefix(name, "x-pomerium-") ||
		strings.HasPrefix(name, "x-remote-") ||
		strings.HasPrefix(name, "x-spiffe-") ||
		strings.HasPrefix(name, "x-ssl-client-") ||
		strings.HasPrefix(name, "x-tls-client-") ||
		strings.HasPrefix(name, "x-user-") ||
		strings.HasPrefix(name, "x_ssl_client_") {
		return true
	}
	switch name {
	case "dpop",
		"x-client-cert",
		"x-client-dn",
		"x-email",
		"x-groups",
		"x-principal",
		"x-roles",
		"x-subject",
		"x-user",
		"x-username":
		return true
	default:
		return false
	}
}

// transportForInstance picks the outbound class for an instance. A Plex
// instance is plex.tv -- an internet host that rides the admin's outbound proxy
// like any other; every other instance type is a LAN service and never does.
func transportForInstance(serviceType string) http.RoundTripper {
	if serviceType == "plex" {
		return httpx.External()
	}
	return httpx.Internal()
}
