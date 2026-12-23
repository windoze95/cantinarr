package lidarr

import (
	"errors"
	"slices"
)

// Lidarr records the submitting User-Agent on the native command. Its POST
// can also return an existing equal command queued by somebody else.
type albumSearchReceipt struct {
	ID              int    `json:"id"`
	Name            string `json:"name"`
	Status          string `json:"status"`
	ClientUserAgent string `json:"clientUserAgent"`
	Body            struct {
		AlbumIDs []int `json:"albumIds"`
	} `json:"body"`
}

func (r albumSearchReceipt) confirms(albumID int, attempt string) bool {
	return attempt != "" && r.ID > 0 && r.Name == "AlbumSearch" && r.ClientUserAgent == "Cantinarr-AlbumSearch/"+attempt &&
		slices.Equal(r.Body.AlbumIDs, []int{albumID}) &&
		(r.Status == "queued" || r.Status == "started" || r.Status == "completed")
}

// SubmitRequestSearch is the delivery worker's one-album handoff. Manual
// management commands deliberately do not carry a request attempt marker.
func (c *Client) SubmitRequestSearch(albumID int, attempt string) (int, error) {
	if albumID <= 0 || attempt == "" {
		return 0, errors.New("missing album search identity")
	}
	var receipt albumSearchReceipt
	clone := *c
	clone.userAgent = "Cantinarr-AlbumSearch/" + attempt
	if err := clone.do("POST", "/api/v1/command", map[string]any{"name": "AlbumSearch", "albumIds": []int{albumID}}, &receipt); err != nil {
		return 0, err
	}
	if !receipt.confirms(albumID, attempt) {
		return 0, errors.New("album search receipt could not be confirmed")
	}
	return receipt.ID, nil
}

// FindRequestSearch reconciles a lost reply. The exact submission nonce is
// stronger than a local clock window: a concurrent manual search, a previous
// request, and even the same request's rejected attempts are distinct.
func (c *Client) FindRequestSearch(albumID int, attempt string) (int, error) {
	var commands []albumSearchReceipt
	if err := c.do("GET", "/api/v1/command", nil, &commands); err != nil {
		return 0, err
	}
	for _, command := range commands {
		if command.confirms(albumID, attempt) {
			return command.ID, nil
		}
	}
	return 0, nil
}
