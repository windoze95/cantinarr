// Package urlguard owns the shared credential-name boundary for client-facing URLs.
package urlguard

import (
	"strings"
	"unicode"
)

// SensitiveObjectName deliberately normalizes common casing/separator variants.
// Suffix matching covers provider-specific names such as prowlarrApiKey and
// webhookToken without treating an ordinary field named "key" as a secret.
func SensitiveObjectName(name string) bool {
	n := normalizeSensitiveName(name)
	if n == "auth" || n == "cookie" || n == "setcookie" {
		return true
	}
	for _, suffix := range []string{
		"apikey", "password", "passwd", "passphrase", "privatekey",
		"secretaccesskey", "secretkey", "secret", "token",
		"authorization", "credential", "credentials",
	} {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}

// Query parameters are access-bearing more often than ordinary object fields,
// so their rule is intentionally stricter: a bare key or signed-URL credential
// is redacted without forcing every JSON property named "key" to disappear.
func SensitiveQueryName(name string) bool {
	if SensitiveObjectName(name) {
		return true
	}
	n := normalizeSensitiveName(name)
	switch n {
	case "key", "sig", "signature", "authkey", "accesskey", "awsaccesskeyid":
		return true
	}
	for _, suffix := range []string{"signature", "credential", "credentials", "authkey", "accesskey", "signingkey"} {
		if strings.HasSuffix(n, suffix) {
			return true
		}
	}
	return false
}

func normalizeSensitiveName(name string) string {
	var normalized strings.Builder
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			normalized.WriteRune(r)
		}
	}
	return normalized.String()
}
