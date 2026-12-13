package books

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

// ISBNdb uses the ISBNdb API v2. A paid key is required.
type ISBNdb struct {
	BaseURL string
	APIKey  string
	http    *httpDoer
}

// NewISBNdb picks the host and rate limit for the subscription plan:
// basic (1 req/s), premium (3 req/s) or pro (5 req/s).
func NewISBNdb(key, plan string) *ISBNdb {
	base, rate := "https://api2.isbndb.com", 1.0
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "premium":
		base, rate = "https://api.premium.isbndb.com", 3
	case "pro", "enterprise":
		base, rate = "https://api.pro.isbndb.com", 5
	}
	return &ISBNdb{BaseURL: base, APIKey: strings.TrimSpace(key), http: newHTTP(rate)}
}

func (s *ISBNdb) ID() string       { return "isbndb" }
func (s *ISBNdb) Name() string     { return "ISBNdb" }
func (s *ISBNdb) Kinds() []Kind    { return []Kind{KindEbook, KindAudiobook} }
func (s *ISBNdb) Configured() bool { return s.APIKey != "" }

type isbndbBook struct {
	Title         string   `json:"title"`
	TitleLong     string   `json:"title_long"`
	ISBN          string   `json:"isbn"`
	ISBN13        string   `json:"isbn13"`
	ISBN10        string   `json:"isbn10"`
	Publisher     string   `json:"publisher"`
	DatePublished string   `json:"date_published"`
	Authors       []string `json:"authors"`
	Synopsis      string   `json:"synopsis"`
	Synopsys      string   `json:"synopsys"` // older API spelling
	Overview      string   `json:"overview"`
	Image         string   `json:"image"`
	ImageOriginal string   `json:"image_original"`
	Pages         int      `json:"pages"`
	Language      string   `json:"language"`
	Subjects      []string `json:"subjects"`
	Binding       string   `json:"binding"`
	Edition       string   `json:"edition"`
}

func (s *ISBNdb) headers() map[string]string { return map[string]string{"Authorization": s.APIKey} }

func (s *ISBNdb) Search(ctx context.Context, q Query) ([]Book, error) {
	if !s.Configured() {
		return nil, ErrNotConfigured
	}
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
	v := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(limitOr(q.Limit, 10))}}
	if q.Language != "" {
		v.Set("language", q.Language)
	}
	// Title-only searches are more precise; fall back to full text.
	if q.Text == "" && q.Title != "" && q.Author == "" {
		v.Set("column", "title")
		term = q.Title
	}
	var out struct {
		Books []isbndbBook `json:"books"`
	}
	if _, err := s.http.getJSON(ctx, s.BaseURL+"/books/"+url.PathEscape(term)+"?"+v.Encode(), s.headers(), &out); err != nil {
		return nil, err
	}
	res := make([]Book, 0, len(out.Books))
	for _, b := range out.Books {
		res = append(res, s.from(b))
	}
	return res, nil
}

func (s *ISBNdb) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	return s.FetchISBN(ctx, id, q)
}

func (s *ISBNdb) FetchISBN(ctx context.Context, isbn string, q Query) (*Book, error) {
	if !s.Configured() {
		return nil, ErrNotConfigured
	}
	isbn = NormalizeISBN(isbn)
	if isbn == "" {
		return nil, nil
	}
	var out struct {
		Book isbndbBook `json:"book"`
	}
	ok, err := s.http.getJSON(ctx, s.BaseURL+"/book/"+isbn+"?with_prices=0", s.headers(), &out)
	if err != nil || !ok || out.Book.Title == "" {
		return nil, err
	}
	b := s.from(out.Book)
	return &b, nil
}

func (s *ISBNdb) from(r isbndbBook) Book {
	isbn := firstISBN(r.ISBN13, r.ISBN, r.ISBN10)
	date := normDate(r.DatePublished)
	b := Book{
		Source:        s.ID(),
		SourceID:      isbn,
		Title:         firstNonEmpty(r.Title, r.TitleLong),
		People:        authorsAs(r.Authors, "author"),
		Publisher:     r.Publisher,
		PublishedDate: date,
		Year:          parseYear(date),
		Description:   cleanText(firstNonEmpty(r.Synopsis, r.Synopsys, r.Overview)),
		ISBN13:        isbn,
		ISBN10:        strings.TrimSpace(r.ISBN10),
		Pages:         r.Pages,
		Language:      r.Language,
		Genres:        trimSubjects(r.Subjects),
		CoverURL:      httpsURL(firstNonEmpty(r.ImageOriginal, r.Image)),
	}
	if isbn != "" {
		b.URL = "https://isbndb.com/book/" + isbn
	}
	if strings.Contains(strings.ToLower(r.Binding), "audio") {
		b.Kind = KindAudiobook
	}
	return b
}
