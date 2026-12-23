package unifiedpush

import (
	"context"
	"errors"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// Publish delegates RFC 8291 encryption and RFC 8292 signing to webpush-go.
// The library never chooses its own HTTP client or a subscriber-supplied URL.
func (d Destination) Publish(ctx context.Context, sub Subscription, public, private string, payload []byte, ttl int) (int, error) {
	if err := sub.Validate(); err != nil {
		return 0, err
	}
	if len(payload) == 0 || len(payload) > 3993 || ttl <= 0 || ttl > 3600 {
		return 0, errors.New("invalid UnifiedPush message")
	}
	endpoint := d.endpoint(sub.Topic)
	client, err := d.client(endpoint)
	if err != nil {
		return 0, err
	}
	return sendEncrypted(ctx, client, endpoint, sub, public, private, payload, ttl)
}

func sendEncrypted(ctx context.Context, client webpush.HTTPClient, endpoint string, sub Subscription, public, private string, payload []byte, ttl int) (int, error) {
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
		Endpoint: endpoint, Keys: webpush.Keys{P256dh: sub.Public, Auth: sub.Auth},
	}, &webpush.Options{
		HTTPClient: client, RecordSize: 4096, TTL: ttl, Subscriber: "https://cantinarr.com",
		VAPIDPublicKey: public, VAPIDPrivateKey: private,
	})
	if err != nil { // net/url errors can include the capability path.
		return 0, ErrUnavailable
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
