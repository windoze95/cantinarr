package unifiedpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

type capturePublish func(*http.Request) (*http.Response, error)

func (capture capturePublish) Do(r *http.Request) (*http.Response, error) { return capture(r) }

func TestEncryptedRecordAndVAPIDAudience(t *testing.T) {
	receiver, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicBytes, err := signer.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	privateBytes, err := signer.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	public := encode(publicBytes)
	auth := make([]byte, 16)
	rand.Read(auth)
	sub := Subscription{Topic: "upABCDEFGHIJKL", Public: encode(receiver.PublicKey().Bytes()), Auth: encode(auth)}
	d := Destination{Origin: "https://ntfy.example.test"}
	payload := []byte(`{"kind":"notification","data":{"tmdb_id":42}}`)
	status, err := sendEncrypted(t.Context(), capturePublish(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != d.endpoint(sub.Topic) || r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") != "300" {
			t.Fatal("unexpected Web Push request")
		}
		signature, key, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "vapid t="), ", k=")
		if !ok || key != public {
			t.Fatal("missing VAPID public key")
		}
		_, err := jwt.Parse(signature, func(*jwt.Token) (any, error) { return &signer.PublicKey, nil },
			jwt.WithAudience(d.Origin), jwt.WithValidMethods([]string{"ES256"}), jwt.WithExpirationRequired())
		if err != nil {
			t.Fatal("invalid VAPID signature or claims")
		}
		record, err := io.ReadAll(r.Body)
		if err != nil || len(record) != 4096 || binary.BigEndian.Uint32(record[16:20]) != 4096 || record[20] != 65 || bytes.Contains(record, payload) {
			t.Fatal("unexpected encrypted record")
		}
		ephemeral, err := ecdh.P256().NewPublicKey(record[21:86])
		if err != nil {
			t.Fatal(err)
		}
		shared, err := receiver.ECDH(ephemeral)
		if err != nil {
			t.Fatal(err)
		}
		derive := func(secret, salt []byte, info string, size int) []byte {
			t.Helper()
			key, err := hkdf.Key(sha256.New, secret, salt, info, size)
			if err != nil {
				t.Fatal(err)
			}
			return key
		}
		ikm := derive(shared, auth, "WebPush: info\x00"+string(receiver.PublicKey().Bytes())+string(ephemeral.Bytes()), 32)
		block, err := aes.NewCipher(derive(ikm, record[:16], "Content-Encoding: aes128gcm\x00", 16))
		if err != nil {
			t.Fatal(err)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			t.Fatal(err)
		}
		plaintext, err := gcm.Open(nil, derive(ikm, record[:16], "Content-Encoding: nonce\x00", 12), record[86:], nil)
		if err != nil || !bytes.Equal(bytes.TrimRight(plaintext, "\x00"), append(bytes.Clone(payload), 2)) {
			t.Fatal("receiver could not recover the original notification")
		}
		return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
	}), d.endpoint(sub.Topic), sub, public, encode(privateBytes), payload, 300)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("publish: status=%d err=%v", status, err)
	}
}
