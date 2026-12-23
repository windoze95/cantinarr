package unifiedpush

import (
	"crypto/ecdh"
	"encoding/base64"
	"errors"
)

// Subscription is the encrypted-at-rest form. Only the operator's destination
// supplies the authority; a subscriber cannot persist an arbitrary URL.
type Subscription struct {
	Topic  string `json:"topic"`
	Public string `json:"p256dh"`
	Auth   string `json:"auth"`
}

func (s Subscription) Validate() error {
	key, err := base64.RawURLEncoding.Strict().DecodeString(s.Public)
	if err != nil {
		return errors.New("invalid public key")
	}
	if _, err = ecdh.P256().NewPublicKey(key); err != nil {
		return errors.New("invalid public key")
	}
	auth, err := base64.RawURLEncoding.Strict().DecodeString(s.Auth)
	if err != nil || len(auth) != 16 {
		return errors.New("invalid subscription secret")
	}
	if !topicPattern.MatchString(s.Topic) {
		return ErrDestination
	}
	return nil
}
