package chaptarr

import (
	"net"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/windoze95/cantinarr-server/internal/urlguard"
	"golang.org/x/net/idna"
)

// ArtworkPolicy is scoped to the configured Chaptarr origin. The zero value
// cannot certify external artwork; a local MediaCover path is still safe to
// send through the authenticated instance proxy.
type ArtworkPolicy struct {
	libraryHost string
}

func NewArtworkPolicy(configuredURL string) ArtworkPolicy {
	u, err := url.Parse(strings.TrimSpace(configuredURL))
	if err != nil || u == nil || u.Opaque != "" || u.User != nil ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return ArtworkPolicy{}
	}
	host := normalizedArtworkHost(u.Hostname())
	return ArtworkPolicy{libraryHost: host}
}

func (c *Client) ArtworkPolicy() ArtworkPolicy { return NewArtworkPolicy(c.baseURL) }

// Host comparisons are deliberately stricter than exact URL origin: do not
// disclose artwork on the configured hostname even at a different scheme or
// port. Normalize IDNA spelling, case and a single DNS root dot.
func normalizedArtworkHost(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	host, err := idna.Lookup.ToASCII(host)
	if err != nil {
		return ""
	}
	return host
}

// artworkURL validates the unredacted input first. Do not turn signed URLs
// into public art by removing their credentials. Reject parser ambiguities,
// traversal and encoded path separators that can cross the proxy boundary.
func artworkURL(raw string) (string, *url.URL) {
	value := strings.TrimSpace(raw)
	if value == "" || strings.ContainsAny(value, "\\#") ||
		strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Opaque != "" || parsed.User != nil ||
		strings.Contains(parsed.Path, "\\") ||
		strings.Contains(parsed.Path, "//") || !utf8.ValidString(parsed.Path) ||
		strings.IndexFunc(parsed.Path, unicode.IsControl) >= 0 {
		return "", nil
	}
	escapedPath := strings.ToLower(parsed.EscapedPath())
	for _, separator := range []string{"%25", "%2f", "%5c"} {
		if strings.Contains(escapedPath, separator) {
			return "", nil
		}
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return "", nil
		}
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return "", nil
	}
	for key, values := range query {
		if sensitiveArtworkQueryName(key) || !utf8.ValidString(key) || strings.IndexFunc(key, unicode.IsControl) >= 0 {
			return "", nil
		}
		for _, qv := range values {
			if unsafeArtworkQueryValue(qv) || !utf8.ValidString(qv) ||
				strings.IndexFunc(qv, unicode.IsControl) >= 0 {
				return "", nil
			}
		}
	}
	return value, parsed
}

// Preserve the previous artwork-specific conservative rule as well as the
// shared classifier. Generic proxy redaction intentionally does not reject
// every name containing "key" or "auth"; artwork must never loosen its prior
// credential checks just to share the common policy.
func sensitiveArtworkQueryName(name string) bool {
	if urlguard.SensitiveQueryName(name) {
		return true
	}
	name = strings.ToLower(name)
	if strings.Contains(name, "%") {
		return true
	}
	for _, fragment := range []string{"key", "token", "secret", "password", "auth", "credential", "signature"} {
		if strings.Contains(name, fragment) {
			return true
		}
	}
	return false
}

func unsafeArtworkQueryValue(value string) bool {
	value = strings.ToLower(value)
	// A nested URL can disclose an unvalidated library origin or credentials.
	// A second decoding layer can conceal the same thing. Ordinary sizes,
	// versions and cache-busting values remain valid.
	return strings.Contains(value, "[redacted]") || strings.Contains(value, "://") ||
		strings.Contains(value, "%") || strings.HasPrefix(value, "//")
}

// Local only accepts the root MediaCover route, never an absolute,
// scheme-relative or traversal path. Keep harmless cache-busting queries.
func (ArtworkPolicy) Local(raw string) string {
	value, parsed := artworkURL(raw)
	if parsed == nil || parsed.Host != "" || parsed.Scheme != "" ||
		!strings.HasPrefix(value, "/MediaCover/") || parsed.Path == "/MediaCover/" {
		return ""
	}
	return value
}

// Provider certifies an independent public-looking HTTP(S) artwork URL at the
// lexical/known-origin boundary. It does not resolve DNS or contact a provider.
func (policy ArtworkPolicy) Provider(raw string) string {
	_, parsed := artworkURL(raw)
	if parsed == nil || policy.libraryHost == "" ||
		(parsed.Scheme != "https" && parsed.Scheme != "http") ||
		parsed.Hostname() == "" || parsed.Path == "" || parsed.Path == "/" {
		return ""
	}
	if port := parsed.Port(); port != "" && (parsed.Scheme == "https" && port != "443" || parsed.Scheme == "http" && port != "80") {
		return ""
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if strings.EqualFold(segment, "MediaCover") || strings.EqualFold(segment, "MediaCoverProxy") {
			return ""
		}
	}
	host := normalizedArtworkHost(parsed.Hostname())
	if host == policy.libraryHost || !publicArtworkHost(host) {
		return ""
	}
	// Canonical scheme/hostname also protects clients with case-sensitive
	// URL routing. Default ports have already been checked.
	parsed.Host = host
	return parsed.String()
}

func publicArtworkHost(host string) bool {
	if host == "" || net.ParseIP(host) != nil || !strings.Contains(host, ".") ||
		strings.Contains(host, ":") {
		return false
	}
	labels := strings.Split(host, ".")
	last := labels[len(labels)-1]
	// Reject alternative numeric IP spellings and private/local suffixes.
	if strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		return false
	}
	for _, suffix := range []string{".local", ".localhost", ".internal", ".lan", ".home", ".home.arpa", ".onion"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return len(host) <= 253
}

// ClientURL validates a previously selected client-facing cover as it is
// read from the in-memory digest cache. It never converts an absolute library
// URL into a proxy path.
func (policy ArtworkPolicy) ClientURL(raw string) string {
	if local := policy.Local(raw); local != "" {
		return local
	}
	return policy.Provider(raw)
}

// SanitizeArtworkJSON operates on raw, decoded Chaptarr proxy responses before
// generic credential redaction. It never contacts the candidate host and never
// publishes the configured hostname. A server-owned marker is attached to each
// normalized image record; unknown/legacy clients can ignore it. A newer app
// must not interpret unmarked absolute URLs as verified provider art.
func (policy ArtworkPolicy) SanitizeArtworkJSON(value any) {
	switch v := value.(type) {
	case []any:
		for _, child := range v {
			policy.SanitizeArtworkJSON(child)
		}
	case map[string]any:
		for key, child := range v {
			switch {
			case strings.EqualFold(key, "images"):
				images, _ := child.([]any)
				safe := make([]any, 0, len(images))
				for _, entry := range images {
					image, ok := entry.(map[string]any)
					if !ok {
						continue
					}
					policy.sanitizeImageRecord(image)
					safe = append(safe, image)
				}
				v[key] = safe
			case strings.EqualFold(key, "remoteCover"):
				raw, _ := child.(string)
				v[key] = policy.Provider(raw)
			default:
				policy.SanitizeArtworkJSON(child)
			}
		}
	}
}

func (policy ArtworkPolicy) sanitizeImageRecord(image map[string]any) {
	// Accept only the canonical wire keys, and remove any case-variant or
	// upstream assertion with the server-owned marker's name. Go map
	// iteration order must not determine which URL is trusted.
	local, _ := image["url"].(string)
	remote, _ := image["remoteUrl"].(string)
	for key := range image {
		if strings.EqualFold(key, "url") || strings.EqualFold(key, "remoteUrl") ||
			strings.EqualFold(key, "artworkVerified") {
			delete(image, key)
		}
	}
	image["url"] = policy.ClientURL(local)
	image["remoteUrl"] = policy.Provider(remote)
	image["artworkVerified"] = true
}
