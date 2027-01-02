package chaptarr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestArtworkPolicySharedCases(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "book_artwork_url_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Input, Local, Provider string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	policy := NewArtworkPolicy("https://Library.Example.:443/chaptarr")
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			if got := policy.Local(test.Input); got != test.Local {
				t.Errorf("local = %q, want %q", got, test.Local)
			}
			if got := policy.Provider(test.Input); got != test.Provider {
				t.Errorf("provider = %q, want %q", got, test.Provider)
			}
		})
	}
}

func TestArtworkPolicyWithoutOriginRejectsExternalArt(t *testing.T) {
	for _, origin := range []string{"", "not a url", "file:///local"} {
		policy := NewArtworkPolicy(origin)
		if got := policy.Provider("https://images.example/safe.jpg"); got != "" {
			t.Errorf("unconfigured policy allowed %q", got)
		}
		if got := policy.Local("/MediaCover/Books/1/cover.jpg"); got == "" {
			t.Error("local path must remain available")
		}
	}
}

func TestArtworkPolicyNormalizesIDNALibraryOrigin(t *testing.T) {
	policy := NewArtworkPolicy("https://Bücher.example./library")
	for _, raw := range []string{"https://xn--bcher-kva.example/art.jpg", "HTTPS://Bücher.example./art.jpg"} {
		if value := policy.Provider(raw); value != "" {
			t.Errorf("same IDNA host slipped through: %q", value)
		}
	}
}
