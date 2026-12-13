package books

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// OpenLibrary uses the free Open Library search, works and ISBN APIs.
type OpenLibrary struct {
	BaseURL  string // default https://openlibrary.org
	CoverURL string // default https://covers.openlibrary.org
	http     *httpDoer
}

func NewOpenLibrary() *OpenLibrary {
	return &OpenLibrary{BaseURL: "https://openlibrary.org", CoverURL: "https://covers.openlibrary.org", http: newHTTP(3)}
}

func (s *OpenLibrary) ID() string       { return "openlibrary" }
func (s *OpenLibrary) Name() string     { return "Open Library" }
func (s *OpenLibrary) Kinds() []Kind    { return []Kind{KindEbook, KindAudiobook} }
func (s *OpenLibrary) Configured() bool { return true }

const olFields = "key,title,subtitle,author_name,first_publish_year,isbn,cover_i,publisher,language,subject,number_of_pages_median,ratings_average,ratings_count,first_sentence"

type olDoc struct {
	Key              string    `json:"key"`
	Title            string    `json:"title"`
	Subtitle         string    `json:"subtitle"`
	AuthorName       []string  `json:"author_name"`
	FirstPublishYear int       `json:"first_publish_year"`
	ISBN             []string  `json:"isbn"`
	CoverI           int       `json:"cover_i"`
	Publisher        []string  `json:"publisher"`
	Language         []string  `json:"language"`
	Subject          []string  `json:"subject"`
	Pages            int       `json:"number_of_pages_median"`
	RatingsAverage   float64   `json:"ratings_average"`
	RatingsCount     int       `json:"ratings_count"`
	FirstSentence    flexArray `json:"first_sentence"`
}

// flexArray accepts a string or an array of strings.
type flexArray []string

func (f *flexArray) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*f = []string{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return nil // ignore unexpected shapes
	}
	*f = many
	return nil
}

// flexText accepts "text" or {"type":..., "value":"text"}.
type flexText string

func (f *flexText) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flexText(s)
		return nil
	}
	var o struct {
		Value string `json:"value"`
	}
	_ = json.Unmarshal(b, &o)
	*f = flexText(o.Value)
	return nil
}

func (s *OpenLibrary) search(ctx context.Context, params url.Values) ([]olDoc, error) {
	params.Set("fields", olFields)
	var out struct {
		Docs []olDoc `json:"docs"`
	}
	if _, err := s.http.getJSON(ctx, s.BaseURL+"/search.json?"+params.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Docs, nil
}

func (s *OpenLibrary) Search(ctx context.Context, q Query) ([]Book, error) {
	p := url.Values{}
	if q.ISBN != "" {
		p.Set("isbn", q.ISBN)
	} else if q.Text != "" {
		p.Set("q", q.Text)
	} else {
		if q.Title != "" {
			p.Set("title", q.Title)
		}
		if q.Author != "" {
			p.Set("author", q.Author)
		}
		if q.Title == "" && q.Author == "" {
			return nil, nil
		}
	}
	p.Set("limit", strconv.Itoa(limitOr(q.Limit, 10)))
	docs, err := s.search(ctx, p)
	if err != nil {
		return nil, err
	}
	out := make([]Book, 0, len(docs))
	for _, d := range docs {
		out = append(out, s.fromDoc(d, q.ISBN))
	}
	return out, nil
}

func (s *OpenLibrary) fromDoc(d olDoc, wantISBN string) Book {
	id := strings.TrimPrefix(d.Key, "/works/")
	isbn := NormalizeISBN(wantISBN)
	if isbn == "" {
		isbn = firstISBN(d.ISBN...)
	}
	b := Book{
		Source:      s.ID(),
		SourceID:    id,
		Title:       d.Title,
		Subtitle:    d.Subtitle,
		People:      authorsAs(d.AuthorName, "author"),
		Year:        d.FirstPublishYear,
		ISBN13:      isbn,
		Pages:       d.Pages,
		Genres:      trimSubjects(d.Subject),
		RatingCount: d.RatingsCount,
		URL:         "https://openlibrary.org" + d.Key,
	}
	if d.FirstPublishYear > 0 {
		b.PublishedDate = strconv.Itoa(d.FirstPublishYear)
	}
	if len(d.Publisher) > 0 {
		b.Publisher = d.Publisher[0]
	}
	if len(d.Language) > 0 {
		b.Language = d.Language[0]
	}
	if d.RatingsAverage > 0 {
		b.Rating = d.RatingsAverage * 2
	}
	if d.CoverI > 0 {
		b.CoverURL = fmt.Sprintf("%s/b/id/%d-L.jpg", s.CoverURL, d.CoverI)
	}
	if len(d.FirstSentence) > 0 {
		b.Description = d.FirstSentence[0]
	}
	return b
}

func trimSubjects(in []string) []string {
	var out []string
	for _, s := range in {
		if len(s) > 40 || strings.Contains(s, "=") || strings.HasPrefix(strings.ToLower(s), "nyt:") {
			continue
		}
		out = append(out, s)
		if len(out) == 8 {
			break
		}
	}
	return uniqStrings(out)
}

type olWork struct {
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle"`
	Description flexText `json:"description"`
	Subjects    []string `json:"subjects"`
	Covers      []int    `json:"covers"`
	FirstPub    string   `json:"first_publish_date"`
}

// Fetch loads a work (OL...W) and enriches it from the search index.
func (s *OpenLibrary) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "/works/")
	if id == "" {
		return nil, nil
	}
	if strings.HasSuffix(id, "M") { // edition key
		return s.fetchEdition(ctx, s.BaseURL+"/books/"+url.PathEscape(id)+".json", "")
	}
	var w olWork
	ok, err := s.http.getJSON(ctx, s.BaseURL+"/works/"+url.PathEscape(id)+".json", nil, &w)
	if err != nil || !ok {
		return nil, err
	}
	b := Book{Source: s.ID(), SourceID: id, Title: w.Title, Subtitle: w.Subtitle, URL: "https://openlibrary.org/works/" + id}
	// The search index carries author names, ISBNs and ratings for the work.
	if docs, err := s.search(ctx, url.Values{"q": {"key:/works/" + id}, "limit": {"1"}}); err == nil && len(docs) > 0 {
		b = s.fromDoc(docs[0], "")
		b.SourceID = id
	}
	if d := cleanText(string(w.Description)); d != "" {
		b.Description = d
	}
	if len(w.Subjects) > 0 {
		b.Genres = trimSubjects(w.Subjects)
	}
	if len(w.Covers) > 0 && w.Covers[0] > 0 {
		b.CoverURL = fmt.Sprintf("%s/b/id/%d-L.jpg", s.CoverURL, w.Covers[0])
	}
	if b.PublishedDate == "" {
		b.PublishedDate = normDate(w.FirstPub)
	}
	return &b, nil
}

type olEdition struct {
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle"`
	Publishers  []string `json:"publishers"`
	PublishDate string   `json:"publish_date"`
	Pages       int      `json:"number_of_pages"`
	ISBN13      []string `json:"isbn_13"`
	ISBN10      []string `json:"isbn_10"`
	Covers      []int    `json:"covers"`
	Description flexText `json:"description"`
	Works       []struct {
		Key string `json:"key"`
	} `json:"works"`
}

// FetchISBN resolves an ISBN to its edition, then merges in the work.
func (s *OpenLibrary) FetchISBN(ctx context.Context, isbn string, q Query) (*Book, error) {
	isbn = NormalizeISBN(isbn)
	if isbn == "" {
		return nil, nil
	}
	return s.fetchEdition(ctx, s.BaseURL+"/isbn/"+isbn+".json", isbn)
}

func (s *OpenLibrary) fetchEdition(ctx context.Context, u, isbn string) (*Book, error) {
	var e olEdition
	ok, err := s.http.getJSON(ctx, u, nil, &e)
	if err != nil || !ok {
		return nil, err
	}
	var b *Book
	if len(e.Works) > 0 {
		b, _ = s.Fetch(ctx, strings.TrimPrefix(e.Works[0].Key, "/works/"), Query{})
	}
	if b == nil {
		b = &Book{Source: s.ID(), Title: e.Title}
	}
	// Edition-level fields win: they describe this exact ISBN.
	if e.Title != "" {
		b.Title = e.Title
	}
	if e.Subtitle != "" {
		b.Subtitle = e.Subtitle
	}
	if len(e.Publishers) > 0 {
		b.Publisher = e.Publishers[0]
	}
	if d := normDate(e.PublishDate); d != "" {
		b.PublishedDate = d
		b.Year = parseYear(d)
	}
	if e.Pages > 0 {
		b.Pages = e.Pages
	}
	if n := firstISBN(append(e.ISBN13, e.ISBN10...)...); n != "" {
		b.ISBN13 = n
	} else if isbn != "" {
		b.ISBN13 = isbn
	}
	if len(e.Covers) > 0 && e.Covers[0] > 0 {
		b.CoverURL = fmt.Sprintf("%s/b/id/%d-L.jpg", s.CoverURL, e.Covers[0])
	}
	if d := cleanText(string(e.Description)); d != "" && b.Description == "" {
		b.Description = d
	}
	return b, nil
}

func limitOr(n, def int) int {
	if n <= 0 || n > 40 {
		return def
	}
	return n
}
