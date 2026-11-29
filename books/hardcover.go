package books

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// Hardcover uses the Hardcover GraphQL API. A personal API token is required
// (hardcover.app → Settings → API).
type Hardcover struct {
	BaseURL string // default https://api.hardcover.app/v1/graphql
	Token   string
	http    *httpDoer
}

func NewHardcover(token string) *Hardcover {
	token = strings.TrimSpace(token)
	token = strings.TrimSpace(strings.TrimPrefix(token, "Bearer"))
	return &Hardcover{BaseURL: "https://api.hardcover.app/v1/graphql", Token: token, http: newHTTP(1)}
}

func (s *Hardcover) ID() string       { return "hardcover" }
func (s *Hardcover) Name() string     { return "Hardcover" }
func (s *Hardcover) Kinds() []Kind    { return []Kind{KindEbook, KindAudiobook} }
func (s *Hardcover) Configured() bool { return s.Token != "" }

func (s *Hardcover) gql(ctx context.Context, query string, vars map[string]any, out any) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	_, err := s.http.doJSON(ctx, http.MethodPost, s.BaseURL, map[string]string{
		"Authorization": "Bearer " + s.Token,
		"Content-Type":  "application/json",
	}, bytes.NewReader(body), &env)
	if err != nil {
		return err
	}
	if len(env.Errors) > 0 {
		return errors.New("hardcover: " + env.Errors[0].Message)
	}
	return json.Unmarshal(env.Data, out)
}

type hcDoc struct {
	ID          json.Number `json:"id"`
	Title       string      `json:"title"`
	Subtitle    string      `json:"subtitle"`
	AuthorNames []string    `json:"author_names"`
	ReleaseYear int         `json:"release_year"`
	ReleaseDate string      `json:"release_date"`
	ISBNs       []string    `json:"isbns"`
	Description string      `json:"description"`
	Slug        string      `json:"slug"`
	Rating      float64     `json:"rating"`
	RatingsCnt  int         `json:"ratings_count"`
	Pages       int         `json:"pages"`
	Genres      []string    `json:"genres"`
	SeriesNames []string    `json:"series_names"`
	Image       struct {
		URL string `json:"url"`
	} `json:"image"`
	Featured *struct {
		Position json.Number `json:"position"`
		Series   struct {
			Name string `json:"name"`
		} `json:"series"`
	} `json:"featured_series"`
}

const hcSearch = `query Search($q: String!, $n: Int!) {
  search(query: $q, query_type: "Book", per_page: $n, page: 1) { results }
}`

func (s *Hardcover) Search(ctx context.Context, q Query) ([]Book, error) {
	term := q.ISBN
	if term == "" {
		term = searchTerms(q)
	}
	if term == "" {
		return nil, nil
	}
	var out struct {
		Search struct {
			Results struct {
				Hits []struct {
					Document hcDoc `json:"document"`
				} `json:"hits"`
			} `json:"results"`
		} `json:"search"`
	}
	if err := s.gql(ctx, hcSearch, map[string]any{"q": term, "n": limitOr(q.Limit, 10)}, &out); err != nil {
		return nil, err
	}
	var res []Book
	for _, h := range out.Search.Results.Hits {
		res = append(res, s.fromDoc(h.Document, q.ISBN))
	}
	return res, nil
}

func (s *Hardcover) fromDoc(d hcDoc, wantISBN string) Book {
	isbn := NormalizeISBN(wantISBN)
	if isbn == "" {
		isbn = firstISBN(d.ISBNs...)
	}
	date := normDate(d.ReleaseDate)
	if date == "" && d.ReleaseYear > 0 {
		date = strconv.Itoa(d.ReleaseYear)
	}
	b := Book{
		Source:        s.ID(),
		SourceID:      d.ID.String(),
		Title:         d.Title,
		Subtitle:      d.Subtitle,
		People:        authorsAs(d.AuthorNames, "author"),
		PublishedDate: date,
		Year:          firstPositive(d.ReleaseYear, parseYear(date)),
		ISBN13:        isbn,
		Description:   cleanText(d.Description),
		Pages:         d.Pages,
		Genres:        uniqStrings(d.Genres),
		CoverURL:      d.Image.URL,
		RatingCount:   d.RatingsCnt,
	}
	if d.Rating > 0 {
		b.Rating = d.Rating * 2
	}
	if d.Slug != "" {
		b.URL = "https://hardcover.app/books/" + d.Slug
	}
	if d.Featured != nil && d.Featured.Series.Name != "" {
		b.SeriesName = d.Featured.Series.Name
		b.SeriesPosition = d.Featured.Position.String()
	} else if len(d.SeriesNames) > 0 {
		b.SeriesName = d.SeriesNames[0]
	}
	return b
}

const hcBook = `query Book($id: Int!) {
  books(where: {id: {_eq: $id}}, limit: 1) {
    id title subtitle description release_date release_year pages rating ratings_count slug
    image { url }
    cached_contributors
    cached_tags
  }
}`

func (s *Hardcover) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	n, err := strconv.Atoi(strings.TrimSpace(id))
	if err != nil {
		return nil, nil
	}
	var out struct {
		Books []struct {
			hcDoc
			Contributors []struct {
				Author struct {
					Name string `json:"name"`
				} `json:"author"`
				Contribution *string `json:"contribution"`
			} `json:"cached_contributors"`
			Tags map[string][]struct {
				Tag string `json:"tag"`
			} `json:"cached_tags"`
		} `json:"books"`
	}
	if err := s.gql(ctx, hcBook, map[string]any{"id": n}, &out); err != nil {
		return nil, err
	}
	if len(out.Books) == 0 {
		return nil, nil
	}
	r := out.Books[0]
	b := s.fromDoc(r.hcDoc, "")
	b.People = nil
	for _, c := range r.Contributors {
		role := "author"
		if c.Contribution != nil && *c.Contribution != "" {
			role = strings.ToLower(*c.Contribution)
		}
		if c.Author.Name != "" {
			b.People = append(b.People, Person{Name: c.Author.Name, Role: role})
		}
	}
	for _, t := range r.Tags["Genre"] {
		b.Genres = append(b.Genres, t.Tag)
	}
	b.Genres = uniqStrings(b.Genres)
	return &b, nil
}

func firstPositive(v ...int) int {
	for _, n := range v {
		if n > 0 {
			return n
		}
	}
	return 0
}
