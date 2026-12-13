package books

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

// GoogleBooks uses the Books API v1. The key is optional but raises quota.
type GoogleBooks struct {
	BaseURL string // default https://www.googleapis.com/books/v1
	APIKey  string
	http    *httpDoer
}

func NewGoogleBooks(key string) *GoogleBooks {
	return &GoogleBooks{BaseURL: "https://www.googleapis.com/books/v1", APIKey: strings.TrimSpace(key), http: newHTTP(5)}
}

func (s *GoogleBooks) ID() string       { return "googlebooks" }
func (s *GoogleBooks) Name() string     { return "Google Books" }
func (s *GoogleBooks) Kinds() []Kind    { return []Kind{KindEbook, KindAudiobook} }
func (s *GoogleBooks) Configured() bool { return true }

type gbVolume struct {
	ID         string `json:"id"`
	VolumeInfo struct {
		Title               string   `json:"title"`
		Subtitle            string   `json:"subtitle"`
		Authors             []string `json:"authors"`
		Publisher           string   `json:"publisher"`
		PublishedDate       string   `json:"publishedDate"`
		Description         string   `json:"description"`
		IndustryIdentifiers []struct {
			Type       string `json:"type"`
			Identifier string `json:"identifier"`
		} `json:"industryIdentifiers"`
		PageCount     int      `json:"pageCount"`
		Categories    []string `json:"categories"`
		AverageRating float64  `json:"averageRating"`
		RatingsCount  int      `json:"ratingsCount"`
		Language      string   `json:"language"`
		InfoLink      string   `json:"infoLink"`
		ImageLinks    struct {
			SmallThumbnail string `json:"smallThumbnail"`
			Thumbnail      string `json:"thumbnail"`
			Small          string `json:"small"`
			Medium         string `json:"medium"`
			Large          string `json:"large"`
			ExtraLarge     string `json:"extraLarge"`
		} `json:"imageLinks"`
	} `json:"volumeInfo"`
}

func (s *GoogleBooks) withKey(v url.Values) string {
	if s.APIKey != "" {
		v.Set("key", s.APIKey)
	}
	return v.Encode()
}

func (s *GoogleBooks) Search(ctx context.Context, q Query) ([]Book, error) {
	var terms []string
	switch {
	case q.ISBN != "":
		terms = append(terms, "isbn:"+q.ISBN)
	case q.Text != "":
		terms = append(terms, q.Text)
	default:
		if q.Title != "" {
			terms = append(terms, "intitle:"+q.Title)
		}
		if q.Author != "" {
			terms = append(terms, "inauthor:"+q.Author)
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	v := url.Values{"q": {strings.Join(terms, " ")}, "maxResults": {strconv.Itoa(limitOr(q.Limit, 10))}, "printType": {"books"}}
	if q.Language != "" && len(q.Language) == 2 {
		v.Set("langRestrict", q.Language)
	}
	var out struct {
		Items []gbVolume `json:"items"`
	}
	if _, err := s.http.getJSON(ctx, s.BaseURL+"/volumes?"+s.withKey(v), nil, &out); err != nil {
		return nil, err
	}
	books := make([]Book, 0, len(out.Items))
	for _, it := range out.Items {
		books = append(books, s.fromVolume(it))
	}
	return books, nil
}

func (s *GoogleBooks) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var v gbVolume
	ok, err := s.http.getJSON(ctx, s.BaseURL+"/volumes/"+url.PathEscape(id)+"?"+s.withKey(url.Values{}), nil, &v)
	if err != nil || !ok {
		return nil, err
	}
	b := s.fromVolume(v)
	return &b, nil
}

func (s *GoogleBooks) FetchISBN(ctx context.Context, isbn string, q Query) (*Book, error) {
	res, err := s.Search(ctx, Query{ISBN: NormalizeISBN(isbn), Limit: 1})
	if err != nil || len(res) == 0 {
		return nil, err
	}
	// Search results are abbreviated; load the full volume.
	if full, err := s.Fetch(ctx, res[0].SourceID, q); err == nil && full != nil {
		return full, nil
	}
	return &res[0], nil
}

func (s *GoogleBooks) fromVolume(v gbVolume) Book {
	vi := v.VolumeInfo
	var isbns []string
	for _, id := range vi.IndustryIdentifiers {
		if strings.HasPrefix(id.Type, "ISBN") {
			isbns = append(isbns, id.Identifier)
		}
	}
	img := vi.ImageLinks
	cover := firstNonEmpty(img.ExtraLarge, img.Large, img.Medium, img.Small, img.Thumbnail, img.SmallThumbnail)
	if cover != "" {
		cover = strings.ReplaceAll(httpsURL(cover), "&edge=curl", "")
		if img.Large == "" && img.ExtraLarge == "" && strings.Contains(cover, "zoom=1") {
			cover = strings.Replace(cover, "zoom=1", "zoom=0", 1) // largest available
		}
	}
	var genres []string
	for _, c := range vi.Categories {
		for _, part := range strings.Split(c, "/") {
			genres = append(genres, strings.TrimSpace(part))
		}
	}
	date := normDate(vi.PublishedDate)
	b := Book{
		Source:        s.ID(),
		SourceID:      v.ID,
		Title:         vi.Title,
		Subtitle:      vi.Subtitle,
		People:        authorsAs(vi.Authors, "author"),
		Publisher:     vi.Publisher,
		PublishedDate: date,
		Year:          parseYear(date),
		Description:   cleanText(vi.Description),
		ISBN13:        firstISBN(isbns...),
		Pages:         vi.PageCount,
		Genres:        uniqStrings(genres),
		Language:      vi.Language,
		CoverURL:      cover,
		RatingCount:   vi.RatingsCount,
		URL:           httpsURL(vi.InfoLink),
	}
	if vi.AverageRating > 0 {
		b.Rating = vi.AverageRating * 2
	}
	return b
}
