// Package books holds the book metadata sources and the engine that searches
// them in parallel, merges duplicates and fills gaps between sources.
// It depends on the standard library only.
package books

import (
	"context"
	"strings"
)

// Kind is the library item type a lookup is for.
type Kind string

const (
	KindAny       Kind = ""
	KindEbook     Kind = "ebook"
	KindAudiobook Kind = "audiobook"
)

// ParseKind maps a Silo item_type (or a query string value) to a Kind.
func ParseKind(s string) Kind {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "ebook", "book", "books", "ebooks":
		return KindEbook
	case "audiobook", "audiobooks", "audio":
		return KindAudiobook
	}
	return KindAny
}

// Query is a search request.
type Query struct {
	Title string
	// Text is free text that may hold a title and an author together, as
	// Silo sends it ("Dune Frank Herbert"). Sources search it as keywords
	// and ranking works out which words are the author.
	Text     string
	Author   string
	ISBN     string
	ASIN     string
	Year     int
	Kind     Kind
	Region   string
	Limit    int
	Language string
}

// Person is a contributor.
type Person struct {
	Name string `json:"name"`
	Role string `json:"role"` // author, narrator, translator, illustrator, editor
}

// Book is one record. Engine-merged records carry every source's ID in IDs.
type Book struct {
	Source         string            `json:"source"`
	SourceID       string            `json:"source_id"`
	Kind           Kind              `json:"kind,omitempty"`
	Title          string            `json:"title"`
	Subtitle       string            `json:"subtitle,omitempty"`
	People         []Person          `json:"people,omitempty"`
	Description    string            `json:"description,omitempty"`
	Publisher      string            `json:"publisher,omitempty"`
	PublishedDate  string            `json:"published_date,omitempty"` // YYYY, YYYY-MM or YYYY-MM-DD
	Year           int               `json:"year,omitempty"`
	ISBN13         string            `json:"isbn13,omitempty"`
	ISBN10         string            `json:"isbn10,omitempty"`
	ASIN           string            `json:"asin,omitempty"`
	Language       string            `json:"language,omitempty"`
	Pages          int               `json:"pages,omitempty"`
	RuntimeMinutes int               `json:"runtime_minutes,omitempty"`
	Genres         []string          `json:"genres,omitempty"`
	SeriesName     string            `json:"series_name,omitempty"`
	SeriesPosition string            `json:"series_position,omitempty"`
	CoverURL       string            `json:"cover_url,omitempty"`
	Rating         float64           `json:"rating,omitempty"` // normalised to 0-10
	RatingCount    int               `json:"rating_count,omitempty"`
	URL            string            `json:"url,omitempty"`
	IDs            map[string]string `json:"ids,omitempty"`     // source -> id, plus isbn/asin
	Sources        []string          `json:"sources,omitempty"` // sources that contributed
	Score          float64           `json:"score,omitempty"`
}

// Authors returns contributor names with the author role.
func (b *Book) Authors() []string {
	var out []string
	for _, p := range b.People {
		if p.Role == "" || p.Role == "author" {
			out = append(out, p.Name)
		}
	}
	return out
}

// Source is one upstream metadata provider.
type Source interface {
	ID() string
	Name() string
	// Kinds lists the item kinds the source has data for.
	Kinds() []Kind
	// Configured reports whether required credentials are present.
	Configured() bool
	Search(ctx context.Context, q Query) ([]Book, error)
	// Fetch loads one record by this source's own ID.
	Fetch(ctx context.Context, id string, q Query) (*Book, error)
}

// ISBNFetcher is implemented by sources with a direct ISBN lookup.
type ISBNFetcher interface {
	FetchISBN(ctx context.Context, isbn string, q Query) (*Book, error)
}

// ASINFetcher is implemented by sources with a direct ASIN lookup.
type ASINFetcher interface {
	FetchASIN(ctx context.Context, asin string, q Query) (*Book, error)
}

func supports(s Source, k Kind) bool {
	if k == KindAny {
		return true
	}
	for _, sk := range s.Kinds() {
		if sk == k {
			return true
		}
	}
	return false
}
