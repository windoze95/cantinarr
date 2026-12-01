// Package unifiedpush delivers to the ntfy service selected by the operator.
// It does not provide an HTTP client for arbitrary distributor endpoints.
package unifiedpush

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/windoze95/cantinarr-server/internal/httpx"
)

var (
	ErrDestination = errors.New("unsupported UnifiedPush destination")
	ErrUnavailable = errors.New("UnifiedPush service unavailable")
	topicPattern   = regexp.MustCompile(`^up[A-Za-z0-9]{12}$`)
	hostPattern    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$`)
)

type Destination struct {
	Origin         string `json:"origin"`
	PrivateAddress string `json:"private_address"`
}

// Validate requires a canonical HTTPS origin. The optional private address is
// an operator-supplied dial pin, not a subnet or an endpoint-supplied address.
func (d Destination) Validate() error {
	u, err := url.Parse(d.Origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || d.Origin != "https://"+u.Host ||
		u.User != nil || len(d.Origin) > 512 || strings.HasSuffix(u.Host, ":") {
		return ErrDestination
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	if ipErr != nil && !hostPattern.MatchString(host) {
		return ErrDestination
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return ErrDestination
		}
	}
	if d.PrivateAddress != "" {
		pin, err := netip.ParseAddr(d.PrivateAddress)
		if err != nil || !pin.IsPrivate() || pin.Zone() != "" || pin.Is4In6() ||
			(ipErr == nil && ip != pin) {
			return ErrDestination
		}
	} else if ipErr == nil && !publicAddress(ip) {
		return ErrDestination
	}
	return nil
}

// Topic accepts exactly the shape emitted by ntfy Android. Reconstruct rather
// than normalizing a supplied URL (there is no user-controlled host or query).
func (d Destination) Topic(endpoint string) (string, error) {
	if len(endpoint) > 1000 || d.Validate() != nil {
		return "", ErrDestination
	}
	topic := strings.TrimSuffix(strings.TrimPrefix(endpoint, d.Origin+"/"), "?up=1")
	if !topicPattern.MatchString(topic) || endpoint != d.endpoint(topic) {
		return "", ErrDestination
	}
	return topic, nil
}

func (d Destination) endpoint(topic string) string { return d.Origin + "/" + topic + "?up=1" }

// GlobalUnicast includes private and special-purpose space. For IPv6 accept
// only global unicast allocations and exclude transition/documentation space.
var specialUse = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicAddress(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is4In6() || ip.Zone() != "" {
		return false
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return false
	}
	for _, reserved := range specialUse {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
}

type lookupFunc func(context.Context, string, string) ([]netip.Addr, error)
type dialFunc func(context.Context, string, string) (net.Conn, error)

func (d Destination) constrainedDial(origin *url.URL, lookup lookupFunc, dial dialFunc) dialFunc {
	port := origin.Port()
	if port == "" {
		port = "443"
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != net.JoinHostPort(origin.Hostname(), port) {
			return nil, ErrDestination
		}
		var addresses []netip.Addr
		if d.PrivateAddress != "" {
			pin, err := netip.ParseAddr(d.PrivateAddress)
			if err != nil || !pin.IsPrivate() || pin.Is4In6() || pin.Zone() != "" {
				return nil, ErrDestination
			}
			addresses = []netip.Addr{pin}
		} else {
			var err error
			addresses, err = lookup(ctx, "ip", origin.Hostname())
			if err != nil || len(addresses) == 0 {
				return nil, ErrUnavailable
			}
			for _, ip := range addresses {
				if !publicAddress(ip.Unmap()) {
					return nil, ErrDestination
				}
			}
		}
		for _, ip := range addresses {
			conn, err := dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
		}
		return nil, ErrUnavailable
	}
}

func (d Destination) client(endpoint string) (*http.Client, error) {
	if _, err := d.Topic(endpoint); err != nil {
		return nil, err
	}
	origin, _ := url.Parse(d.Origin)
	base := httpx.Internal()
	if d.PrivateAddress == "" {
		base = httpx.ExternalTransport()
		if base == nil {
			return nil, ErrDestination
		}
		if base.Proxy != nil {
			proxy, err := base.Proxy(&http.Request{URL: origin})
			if proxy != nil || err != nil {
				// Remote DNS resolution cannot enforce the address check below.
				return nil, ErrDestination
			}
		}
	}
	t := base.Clone()
	t.Proxy = nil
	t.DisableKeepAlives = true
	t.MaxResponseHeaderBytes = 16 << 10
	t.DialTLSContext = nil
	t.DialContext = d.constrainedDial(origin, net.DefaultResolver.LookupNetIP, (&net.Dialer{Timeout: 5 * time.Second}).DialContext)
	return &http.Client{
		Transport: t, Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}
