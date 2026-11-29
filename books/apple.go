package books

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

// AppleBooks uses the free iTunes Search and Lookup APIs (Apple Books
// ebooks and audiobooks).
type AppleBooks struct {
	BaseURL string // default https://itunes.apple.com
	http    *httpDoer
}

func NewAppleBooks() *AppleBooks {
	// Apple allows roughly 20 calls per minute per IP.
	return &AppleBooks{BaseURL: "https://itunes.apple.com", http: newHTTP(0.33)}
}

func (s *AppleBooks) ID() string       { return "apple" }
func (s *AppleBooks) Name() string     { return "Apple Books" }
func (s *AppleBooks) Kinds() []Kind    { return []Kind{KindEbook, KindAudiobook} }
func (s *AppleBooks) Configured() bool { return true }

type itunesItem struct {
	WrapperType     string   `json:"wrapperType"`
	Kind            string   `json:"kind"`
	TrackID         int64    `json:"trackId"`
	CollectionID    int64    `json:"collectionId"`
	TrackName       string   `json:"trackName"`
	CollectionName  string   `json:"collectionName"`
	ArtistName      string   `json:"artistName"`
	Description     string   `json:"description"`
	ReleaseDate     string   `json:"releaseDate"`
	Genres          []string `json:"genres"`
	PrimaryGenre    string   `json:"primaryGenreName"`
	ArtworkURL100   string   `json:"artworkUrl100"`
	ArtworkURL60    string   `json:"artworkUrl60"`
	AverageRating   float64  `json:"averageUserRating"`
	UserRatingCount int      `json:"userRatingCount"`
	TrackViewURL    string   `json:"trackViewUrl"`
	CollectionURL   string   `json:"collectionViewUrl"`
}

func (s *AppleBooks) Search(ctx context.Context, q Query) ([]Book, error) {
	country := itunesCountry(q.Region)
	if q.ISBN != "" {
		b, err := s.FetchISBN(ctx, q.ISBN, q)
		if err != nil || b == nil {
			return nil, err
		}
		return []Book{*b}, nil
	}
	term := searchTerms(q)
	if term == "" {
		return nil, nil
	}
	kinds := []Kind{KindEbook, KindAudiobook}
	if q.Kind != KindAny {
		kinds = []Kind{q.Kind}
	}
	var res []Book
	var lastErr error
	for _, k := range kinds {
		media := "ebook"
		if k == KindAudiobook {
			media = "audiobook"
		}
		v := url.Values{"term": {term}, "media": {media}, "entity": {media}, "limit": {strconv.Itoa(limitOr(q.Limit, 10))}, "country": {country}}
		var out struct {
			Results []itunesItem `json:"results"`
		}
		if _, err := s.http.getJSON(ctx, s.BaseURL+"/search?"+v.Encode(), nil, &out); err != nil {
			lastErr = err
			continue
		}
		for _, it := range out.Results {
			res = append(res, s.from(it))
		}
	}
	if len(res) == 0 {
		return nil, lastErr
	}
	return res, nil
}

func (s *AppleBooks) lookup(ctx context.Context, v url.Values) (*Book, error) {
	var out struct {
		Results []itunesItem `json:"results"`
	}
	if _, err := s.http.getJSON(ctx, s.BaseURL+"/lookup?"+v.Encode(), nil, &out); err != nil {
		return nil, err
	}
	if len(out.Results) == 0 {
		return nil, nil
	}
	b := s.from(out.Results[0])
	return &b, nil
}

func (s *AppleBooks) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	return s.lookup(ctx, url.Values{"id": {id}, "country": {itunesCountry(q.Region)}})
}

func (s *AppleBooks) FetchISBN(ctx context.Context, isbn string, q Query) (*Book, error) {
	isbn = NormalizeISBN(isbn)
	if isbn == "" {
		return nil, nil
	}
	b, err := s.lookup(ctx, url.Values{"isbn": {isbn}, "country": {itunesCountry(q.Region)}})
	if b != nil {
		b.ISBN13 = isbn
	}
	return b, err
}

func (s *AppleBooks) from(it itunesItem) Book {
	audio := it.WrapperType == "audiobook" || strings.Contains(strings.ToLower(it.Kind), "audio")
	id, title, link := it.TrackID, it.TrackName, it.TrackViewURL
	kind := KindEbook
	if audio {
		id, title, link, kind = it.CollectionID, it.CollectionName, it.CollectionURL, KindAudiobook
	}
	title, sub := splitSubtitle(title)
	cover := firstNonEmpty(it.ArtworkURL100, it.ArtworkURL60)
	if cover != "" {
		// Apple serves any size by rewriting the dimensions segment.
		cover = strings.Replace(strings.Replace(cover, "100x100bb", "1200x1200bb", 1), "60x60bb", "1200x1200bb", 1)
	}
	var genres []string
	for _, g := range append(it.Genres, it.PrimaryGenre) {
		if g != "" && g != "Books" && g != "Audiobooks" {
			genres = append(genres, g)
		}
	}
	date := normDate(it.ReleaseDate)
	b := Book{
		Source:        s.ID(),
		SourceID:      strconv.FormatInt(id, 10),
		Kind:          kind,
		Title:         title,
		Subtitle:      sub,
		People:        authorsAs(splitNames(it.ArtistName), "author"),
		Description:   cleanText(it.Description),
		PublishedDate: date,
		Year:          parseYear(date),
		Genres:        uniqStrings(genres),
		CoverURL:      cover,
		RatingCount:   it.UserRatingCount,
		URL:           link,
	}
	if it.AverageRating > 0 {
		b.Rating = it.AverageRating * 2
	}
	return b
}

func itunesCountry(region string) string {
	switch r := strings.ToLower(strings.TrimSpace(region)); r {
	case "", "us":
		return "us"
	case "uk":
		return "gb"
	default:
		return r
	}
}

// splitSubtitle splits "Title: Subtitle".
func splitSubtitle(t string) (string, string) {
	if i := strings.Index(t, ": "); i > 2 {
		return strings.TrimSpace(t[:i]), strings.TrimSpace(t[i+2:])
	}
	return strings.TrimSpace(t), ""
}

func splitNames(s string) []string {
	s = strings.ReplaceAll(s, " & ", ", ")
	s = strings.ReplaceAll(s, " and ", ", ")
	return strings.Split(s, ",")
}
