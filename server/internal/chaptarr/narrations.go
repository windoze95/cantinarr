package chaptarr

import (
	"fmt"
	"net/url"
	"slices"
)

// These contracts were verified on stock 0.9.1000. A general book edit is
// not a substitute for the wanted-copy writer: it can relink existing files.
func (c *Client) SupportsWantedNarrations() (bool, error) {
	var status struct{ AppName, Version string }
	err := c.do("GET", "/api/v1/system/status", nil, &status)
	return status.AppName == "Chaptarr" && (status.Version == "0.9.1000" || status.Version == "0.9.1000.0"), err
}

type NarrationBook struct {
	Book
	AcceptsAny *bool `json:"anyEditionOk"`
}

// Read-only catalog fields must not ride along on an ordinary book add.
type NarrationEdition struct {
	Edition
	ReadingFormatID int      `json:"readingFormatId"`
	NarratorNames   []string `json:"narratorNames"`
	ExistingCopyID  int      `json:"existingCopyId"`
}

func (c *Client) NarrationEditions(bookID int) ([]NarrationEdition, error) {
	var editions []NarrationEdition
	if err := c.do("GET", fmt.Sprintf("/api/v1/edition?bookId=%d", bookID), nil, &editions); err != nil {
		return nil, err
	}
	if editions == nil {
		return nil, fmt.Errorf("library returned an incomplete edition list")
	}
	for _, e := range editions {
		if e.BookID != bookID {
			return nil, fmt.Errorf("library returned an edition outside this book")
		}
	}
	return editions, nil
}

func (c *Client) NarrationBook(id int) (*NarrationBook, error) {
	var book NarrationBook
	err := c.do("GET", fmt.Sprintf("/api/v1/book/%d", id), nil, &book)
	return &book, err
}

func (c *Client) AddWantedNarration(bookID, editionID int) (int, error) {
	var result struct {
		ID           int
		ExistingCopy *bool
	}
	err := c.do("POST", fmt.Sprintf("/api/v1/book/%d/editions/wanted", bookID),
		map[string]any{"editionId": editionID, "searchForNewBook": false}, &result)
	if err != nil {
		return 0, err
	}
	if result.ID <= 0 || result.ExistingCopy == nil {
		return 0, fmt.Errorf("library did not confirm the wanted recording")
	}
	return result.ID, nil
}

type narrationCommand struct {
	ID     int
	Name   string
	Status string
	Body   struct{ BookIDs []int }
}

func (cmd narrationCommand) targets(bookID int) bool {
	return cmd.ID > 0 && cmd.Name == "BookSearch" && slices.Equal(cmd.Body.BookIDs, []int{bookID})
}

// Only acknowledge a search whose command explicitly names this copy alone.
func (c *Client) SearchNarration(bookID int) (int, error) {
	var cmd narrationCommand
	if err := c.do("POST", "/api/v1/command", map[string]any{"name": "BookSearch", "bookIds": []int{bookID}}, &cmd); err != nil {
		return 0, err
	}
	if !cmd.targets(bookID) {
		return 0, fmt.Errorf("library did not confirm the recording search")
	}
	return cmd.ID, nil
}

func (c *Client) NarrationCommandIDs(bookID int) (latest, matching int, err error) {
	var commands []narrationCommand
	err = c.do("GET", "/api/v1/command", nil, &commands)
	for _, cmd := range commands {
		latest = max(latest, cmd.ID)
		if cmd.targets(bookID) {
			matching = max(matching, cmd.ID)
		}
	}
	return
}

// Stock bookfile omits editionId. Its read-only rename preview identifies
// individual files, but omits already-canonical paths and Calibre entries.
// Only a positive join is evidence; never execute a rename or infer ownership
// from an empty preview, a pathname or the book's aggregate file count.
func (c *Client) NarrationFiles(bookID, authorID int) (map[int]int, error) {
	var files []BookFile
	if err := c.do("GET", fmt.Sprintf("/api/v1/bookfile?bookId=%d", bookID), nil, &files); err != nil {
		return nil, err
	}
	if files == nil {
		return nil, fmt.Errorf("library returned an incomplete file list")
	}
	// Keep even an unidentified file in the result. Its presence prevents
	// searching a copy whose existing contents cannot be accounted for.
	linked := make(map[int]int, len(files))
	needsPreview := false
	for _, file := range files {
		if file.ID <= 0 || file.BookID != bookID || file.AuthorID != authorID || file.Size <= 0 || file.MediaType != "audiobook" {
			return nil, fmt.Errorf("library returned an unverifiable audiobook file")
		}
		linked[file.ID] = file.EditionID
		needsPreview = needsPreview || file.EditionID <= 0
	}
	if !needsPreview {
		return linked, nil
	}
	var previews []struct{ BookID, AuthorID, EditionID, BookFileID int }
	query := url.Values{"authorId": {fmt.Sprint(authorID)}, "bookId": {fmt.Sprint(bookID)}}
	if err := c.do("GET", "/api/v1/rename?"+query.Encode(), nil, &previews); err != nil {
		return nil, err
	}
	for _, p := range previews {
		if _, found := linked[p.BookFileID]; found && p.BookID == bookID && p.AuthorID == authorID && p.EditionID > 0 {
			if known := linked[p.BookFileID]; known != 0 && known != p.EditionID {
				return nil, fmt.Errorf("conflicting file edition")
			}
			linked[p.BookFileID] = p.EditionID
		}
	}
	return linked, nil
}

// SearchBookExact accepts only an acknowledged command for this single copy.
// No success is inferred from a 2xx response lacking the command receipt.
func (c *Client) SearchBookExact(bookID int) (int, error) {
	var cmd narrationCommand
	if err := c.do("POST", "/api/v1/command", map[string]any{"name": "BookSearch", "bookIds": []int{bookID}}, &cmd); err != nil {
		return 0, err
	}
	if !cmd.targets(bookID) {
		return 0, fmt.Errorf("library did not confirm the book search")
	}
	switch cmd.Status {
	case "queued", "started", "completed":
		return cmd.ID, nil
	}
	return 0, fmt.Errorf("library did not acknowledge the book search")
}
