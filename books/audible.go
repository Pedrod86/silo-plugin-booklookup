package books

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

// Audible uses Audible's public catalog API (no sign-in) for audiobooks.
type Audible struct {
	BaseURL string // overrides the regional host when set (tests)
	http    *httpDoer
}

func NewAudible() *Audible { return &Audible{http: newHTTP(2)} }

func (s *Audible) ID() string       { return "audible" }
func (s *Audible) Name() string     { return "Audible" }
func (s *Audible) Kinds() []Kind    { return []Kind{KindAudiobook} }
func (s *Audible) Configured() bool { return true }

var audibleTLD = map[string]string{
	"us": "com", "uk": "co.uk", "gb": "co.uk", "ca": "ca", "au": "com.au", "de": "de",
	"fr": "fr", "it": "it", "es": "es", "in": "in", "jp": "co.jp", "br": "com.br",
}

func (s *Audible) base(region string) string {
	if s.BaseURL != "" {
		return s.BaseURL
	}
	tld, ok := audibleTLD[strings.ToLower(strings.TrimSpace(region))]
	if !ok {
		tld = "com"
	}
	return "https://api.audible." + tld
}

const audibleGroups = "contributors,product_desc,product_attrs,product_extended_attrs,media,series,category_ladders,rating"

type audibleProduct struct {
	ASIN     string `json:"asin"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Authors  []struct {
		Name string `json:"name"`
	} `json:"authors"`
	Narrators []struct {
		Name string `json:"name"`
	} `json:"narrators"`
	PublisherName        string            `json:"publisher_name"`
	ReleaseDate          string            `json:"release_date"`
	IssueDate            string            `json:"issue_date"`
	MerchandisingSummary string            `json:"merchandising_summary"`
	PublisherSummary     string            `json:"publisher_summary"`
	RuntimeLengthMin     int               `json:"runtime_length_min"`
	Language             string            `json:"language"`
	ISBN                 string            `json:"isbn"`
	ProductImages        map[string]string `json:"product_images"`
	Series               []struct {
		Title    string `json:"title"`
		Sequence string `json:"sequence"`
	} `json:"series"`
	CategoryLadders []struct {
		Ladder []struct {
			Name string `json:"name"`
		} `json:"ladder"`
	} `json:"category_ladders"`
	Rating struct {
		OverallDistribution struct {
			DisplayAverageRating string `json:"display_average_rating"`
			NumRatings           int    `json:"num_ratings"`
		} `json:"overall_distribution"`
	} `json:"rating"`
}

func (s *Audible) Search(ctx context.Context, q Query) ([]Book, error) {
	if q.ASIN != "" {
		b, err := s.FetchASIN(ctx, q.ASIN, q)
		if err != nil || b == nil {
			return nil, err
		}
		return []Book{*b}, nil
	}
	v := url.Values{
		"num_results":      {strconv.Itoa(limitOr(q.Limit, 10))},
		"products_sort_by": {"Relevance"},
		"response_groups":  {audibleGroups},
		"image_sizes":      {"500,1024"},
	}
	switch {
	case q.ISBN != "":
		v.Set("keywords", q.ISBN)
	case q.Text != "":
		v.Set("keywords", q.Text)
	case q.Title != "" || q.Author != "":
		if q.Title != "" {
			v.Set("title", q.Title)
		}
		if q.Author != "" {
			v.Set("author", q.Author)
		}
	default:
		return nil, nil
	}
	var out struct {
		Products []audibleProduct `json:"products"`
	}
	if _, err := s.http.getJSON(ctx, s.base(q.Region)+"/1.0/catalog/products?"+v.Encode(), nil, &out); err != nil {
		return nil, err
	}
	res := make([]Book, 0, len(out.Products))
	for _, p := range out.Products {
		if p.Title == "" {
			continue
		}
		res = append(res, s.from(p, q.Region))
	}
	return res, nil
}

func (s *Audible) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	return s.FetchASIN(ctx, id, q)
}

func (s *Audible) FetchASIN(ctx context.Context, asin string, q Query) (*Book, error) {
	asin = strings.ToUpper(strings.TrimSpace(asin))
	if asin == "" {
		return nil, nil
	}
	v := url.Values{"response_groups": {audibleGroups}, "image_sizes": {"500,1024"}}
	var out struct {
		Product audibleProduct `json:"product"`
	}
	ok, err := s.http.getJSON(ctx, s.base(q.Region)+"/1.0/catalog/products/"+url.PathEscape(asin)+"?"+v.Encode(), nil, &out)
	if err != nil || !ok || out.Product.Title == "" {
		return nil, err
	}
	b := s.from(out.Product, q.Region)
	return &b, nil
}

func (s *Audible) from(p audibleProduct, region string) Book {
	var people []Person
	for _, a := range p.Authors {
		people = append(people, Person{Name: a.Name, Role: "author"})
	}
	for _, n := range p.Narrators {
		people = append(people, Person{Name: n.Name, Role: "narrator"})
	}
	var genres []string
	for _, l := range p.CategoryLadders {
		for _, c := range l.Ladder {
			genres = append(genres, c.Name)
		}
	}
	date := normDate(firstNonEmpty(p.ReleaseDate, p.IssueDate))
	b := Book{
		Source:         s.ID(),
		SourceID:       p.ASIN,
		Kind:           KindAudiobook,
		Title:          p.Title,
		Subtitle:       p.Subtitle,
		People:         people,
		Publisher:      p.PublisherName,
		PublishedDate:  date,
		Year:           parseYear(date),
		Description:    cleanText(firstNonEmpty(p.PublisherSummary, p.MerchandisingSummary)),
		ASIN:           p.ASIN,
		ISBN13:         NormalizeISBN(p.ISBN),
		Language:       p.Language,
		RuntimeMinutes: p.RuntimeLengthMin,
		Genres:         uniqStrings(genres),
		CoverURL:       firstNonEmpty(p.ProductImages["1024"], p.ProductImages["500"]),
		RatingCount:    p.Rating.OverallDistribution.NumRatings,
		URL:            strings.Replace(s.base(region), "api.", "www.", 1) + "/pd/" + p.ASIN,
	}
	if s.BaseURL != "" {
		b.URL = ""
	}
	if r, err := strconv.ParseFloat(p.Rating.OverallDistribution.DisplayAverageRating, 64); err == nil && r > 0 {
		b.Rating = r * 2
	}
	if len(p.Series) > 0 {
		b.SeriesName, b.SeriesPosition = p.Series[0].Title, p.Series[0].Sequence
	}
	return b
}

// Audnexus is a community audiobook metadata API keyed by ASIN. It has no
// title search, so it only enriches records that already have an ASIN.
type Audnexus struct {
	BaseURL string // default https://api.audnex.us
	http    *httpDoer
}

func NewAudnexus() *Audnexus { return &Audnexus{BaseURL: "https://api.audnex.us", http: newHTTP(2)} }

func (s *Audnexus) ID() string       { return "audnexus" }
func (s *Audnexus) Name() string     { return "Audnexus" }
func (s *Audnexus) Kinds() []Kind    { return []Kind{KindAudiobook} }
func (s *Audnexus) Configured() bool { return true }

func (s *Audnexus) Search(ctx context.Context, q Query) ([]Book, error) {
	if q.ASIN == "" {
		return nil, nil
	}
	b, err := s.FetchASIN(ctx, q.ASIN, q)
	if err != nil || b == nil {
		return nil, err
	}
	return []Book{*b}, nil
}

func (s *Audnexus) Fetch(ctx context.Context, id string, q Query) (*Book, error) {
	return s.FetchASIN(ctx, id, q)
}

type audnexusBook struct {
	ASIN    string `json:"asin"`
	Title   string `json:"title"`
	Sub     string `json:"subtitle"`
	Authors []struct {
		Name string `json:"name"`
	} `json:"authors"`
	Narrators []struct {
		Name string `json:"name"`
	} `json:"narrators"`
	PublisherName string `json:"publisherName"`
	ReleaseDate   string `json:"releaseDate"`
	Summary       string `json:"summary"`
	Description   string `json:"description"`
	Image         string `json:"image"`
	ISBN          string `json:"isbn"`
	Language      string `json:"language"`
	Runtime       int    `json:"runtimeLengthMin"`
	Rating        string `json:"rating"`
	Genres        []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"genres"`
	SeriesPrimary *struct {
		Name     string `json:"name"`
		Position string `json:"position"`
	} `json:"seriesPrimary"`
}

func (s *Audnexus) FetchASIN(ctx context.Context, asin string, q Query) (*Book, error) {
	asin = strings.ToUpper(strings.TrimSpace(asin))
	if asin == "" {
		return nil, nil
	}
	region := strings.ToLower(strings.TrimSpace(q.Region))
	switch region {
	case "":
		region = "us"
	case "gb":
		region = "uk"
	}
	var r audnexusBook
	ok, err := s.http.getJSON(ctx, s.BaseURL+"/books/"+url.PathEscape(asin)+"?region="+url.QueryEscape(region), nil, &r)
	if err != nil || !ok || r.Title == "" {
		return nil, err
	}
	var people []Person
	for _, a := range r.Authors {
		people = append(people, Person{Name: a.Name, Role: "author"})
	}
	for _, n := range r.Narrators {
		people = append(people, Person{Name: n.Name, Role: "narrator"})
	}
	var genres []string
	for _, g := range r.Genres {
		genres = append(genres, g.Name)
	}
	date := normDate(r.ReleaseDate)
	b := &Book{
		Source:         s.ID(),
		SourceID:       r.ASIN,
		Kind:           KindAudiobook,
		Title:          r.Title,
		Subtitle:       r.Sub,
		People:         people,
		Publisher:      r.PublisherName,
		PublishedDate:  date,
		Year:           parseYear(date),
		Description:    cleanText(firstNonEmpty(r.Summary, r.Description)),
		ASIN:           r.ASIN,
		ISBN13:         NormalizeISBN(r.ISBN),
		Language:       r.Language,
		RuntimeMinutes: r.Runtime,
		Genres:         uniqStrings(genres),
		CoverURL:       r.Image,
	}
	if v, err := strconv.ParseFloat(r.Rating, 64); err == nil && v > 0 {
		b.Rating = v * 2
	}
	if r.SeriesPrimary != nil {
		b.SeriesName, b.SeriesPosition = r.SeriesPrimary.Name, r.SeriesPrimary.Position
	}
	return b, nil
}
