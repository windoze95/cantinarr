package unifiedpush

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"testing"
)

func TestApprovedTopicOnly(t *testing.T) {
	d := Destination{Origin: "https://notify.example.invalid"}
	const topic = "up123abc456DEF"
	if got, err := d.Topic(d.Origin + "/" + topic + "?up=1"); err != nil || got != topic {
		t.Fatal("canonical endpoint rejected")
	}
	for _, endpoint := range []string{"", d.Origin + "/general", d.Origin + "/" + topic, "https://other.example.invalid/" + topic + "?up=1"} {
		if _, err := d.Topic(endpoint); !errors.Is(err, ErrDestination) {
			t.Error("unsupported subscription accepted")
		}
	}
}

func TestConnectionUsesOnlyApprovedAddress(t *testing.T) {
	origin, _ := url.Parse("https://notify.example.invalid")
	for _, tc := range []struct {
		name, private string
		resolved      []netip.Addr
		wantDial      string
	}{
		{"private pin", "10.2.0.8", nil, "10.2.0.8:443"},
		{"public DNS", "", []netip.Addr{netip.MustParseAddr("2000:abcd::1")}, "[2000:abcd::1]:443"},
		{"private without pin", "", []netip.Addr{netip.MustParseAddr("10.2.0.8")}, ""},
		{"no addresses", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := Destination{Origin: origin.String(), PrivateAddress: tc.private}
			var dialed string
			lookup := func(context.Context, string, string) ([]netip.Addr, error) {
				if tc.private != "" {
					t.Fatal("private pin resolved again")
				}
				return tc.resolved, nil
			}
			dial := func(_ context.Context, _, addr string) (net.Conn, error) {
				dialed = addr
				return nil, errors.New("offline fixture")
			}
			if d.Validate() != nil {
				t.Fatal("fixture rejected")
			}
			_, _ = d.constrainedDial(origin, lookup, dial)(context.Background(), "tcp", origin.Host+":443")
			if dialed != tc.wantDial {
				t.Errorf("dial %q, want %q", dialed, tc.wantDial)
			}
		})
	}
}
