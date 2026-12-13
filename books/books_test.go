package books

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestISBN(t *testing.T) {
	cases := map[string]string{
		"0-306-40615-2":     "9780306406157",
		"978-0-306-40615-7": "9780306406157",
		"ISBN 0441013597":   "9780441013593",
		"0306406153":        "", // bad check digit
		"hello":             "",
	}
	for in, want := range cases {
		if got := NormalizeISBN(in); got != want {
			t.Errorf("NormalizeISBN(%q) = %q, want %q", in, got, want)
		}
	}
	if got := ISBN10("9780306406157"); got != "0306406152" {
		t.Errorf("ISBN10 = %q", got)
	}
	if !LooksLikeISBN("978-0-441-01359-3") || LooksLikeISBN("Dune 1965") {
		t.Error("LooksLikeISBN")
	}
	if !LooksLikeASIN("B002V1OF70") || LooksLikeASIN("dune") {
		t.Error("LooksLikeASIN")
	}
}

func TestCleanText(t *testing.T) {
	got := cleanText("<p>Hello&nbsp;<b>world</b></p><p>Two  lines</p>")
	if got != "Hello world\nTwo lines" {
		t.Errorf("cleanText = %q", got)
	}
}

const duneISBN = "9780441013593"

// fakeUpstream serves canned responses for every source.
func fakeUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	j := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	// Open Library
	mux.HandleFunc("/ol/search.json", func(w http.ResponseWriter, r *http.Request) {
		j(w, map[string]any{"docs": []any{map[string]any{
			"key": "/works/OL893415W", "title": "Dune", "author_name": []string{"Frank Herbert"},
			"first_publish_year": 1965, "isbn": []string{"0441013597", duneISBN}, "cover_i": 11481354,
			"first_sentence": []string{"In the week before their departure to Arrakis..."},
		}}})
	})
	mux.HandleFunc("/ol/works/OL893415W.json", func(w http.ResponseWriter, r *http.Request) {
		j(w, map[string]any{"title": "Dune", "description": map[string]string{"type": "/type/text", "value": "Set on the desert planet Arrakis."}, "subjects": []string{"Science fiction"}})
	})
	mux.HandleFunc("/ol/isbn/"+duneISBN+".json", func(w http.ResponseWriter, r *http.Request) {
		j(w, map[string]any{"title": "Dune", "publishers": []string{"Ace"}, "publish_date": "2005", "number_of_pages": 528,
			"isbn_13": []string{duneISBN}, "works": []any{map[string]string{"key": "/works/OL893415W"}}})
	})
	// Google Books
	vol := map[string]any{"id": "B1hSG45JCX4C", "volumeInfo": map[string]any{
		"title": "Dune", "authors": []string{"Frank Herbert"}, "publisher": "Penguin", "publishedDate": "2005-08-02",
		"description":         "<p>Set on the desert planet Arrakis, <i>Dune</i> is the story of the boy Paul Atreides, heir to a noble family tasked with ruling an inhospitable world where the only thing of value is the spice melange, a drug capable of extending life and enhancing consciousness.</p>",
		"industryIdentifiers": []any{map[string]string{"type": "ISBN_13", "identifier": duneISBN}},
		"pageCount":           896, "categories": []string{"Fiction / Science Fiction / General"}, "averageRating": 4.5, "ratingsCount": 100,
		"imageLinks": map[string]string{"thumbnail": "http://books.google.com/books/content?id=B1hSG45JCX4C&printsec=frontcover&img=1&zoom=1&edge=curl"},
	}}
	mux.HandleFunc("/gb/volumes", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "gkey" {
			t.Errorf("google key missing: %s", r.URL.RawQuery)
		}
		j(w, map[string]any{"items": []any{vol}})
	})
	mux.HandleFunc("/gb/volumes/B1hSG45JCX4C", func(w http.ResponseWriter, r *http.Request) { j(w, vol) })
	// ISBNdb
	idb := map[string]any{"title": "Dune", "isbn13": duneISBN, "isbn": "0441013597", "authors": []string{"Herbert, Frank"},
		"publisher": "Ace", "date_published": "2005-08-02", "synopsis": "Short.", "image": "https://images.isbndb.com/covers/35/93/9780441013593.jpg", "pages": 528}
	mux.HandleFunc("/isbndb/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "ikey" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/isbndb/book/") {
			j(w, map[string]any{"book": idb})
			return
		}
		j(w, map[string]any{"total": 1, "books": []any{idb}})
	})
	// Hardcover
	mux.HandleFunc("/hc", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer htok" {
			t.Errorf("hardcover auth = %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "search(") {
			j(w, map[string]any{"data": map[string]any{"search": map[string]any{"results": map[string]any{"hits": []any{
				map[string]any{"document": map[string]any{"id": "312460", "title": "Dune", "author_names": []string{"Frank Herbert"},
					"release_year": 1965, "isbns": []string{duneISBN}, "rating": 4.3, "slug": "dune",
					"image":           map[string]string{"url": "https://assets.hardcover.app/dune.jpg"},
					"featured_series": map[string]any{"position": 1, "series": map[string]string{"name": "Dune"}}}},
			}}}}})
			return
		}
		j(w, map[string]any{"data": map[string]any{"books": []any{map[string]any{
			"id": 312460, "title": "Dune", "release_year": 1965, "slug": "dune", "description": "Hardcover description.",
			"image":               map[string]string{"url": "https://assets.hardcover.app/dune.jpg"},
			"cached_contributors": []any{map[string]any{"author": map[string]string{"name": "Frank Herbert"}, "contribution": nil}},
			"cached_tags":         map[string]any{"Genre": []any{map[string]string{"tag": "Science Fiction"}}},
		}}}})
	})
	// Apple
	mux.HandleFunc("/apple/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("media") == "audiobook" {
			j(w, map[string]any{"results": []any{map[string]any{"wrapperType": "audiobook", "collectionId": 1, "collectionName": "Dune (Unabridged)",
				"artistName": "Frank Herbert", "artworkUrl100": "https://is1.mzstatic.com/x/100x100bb.jpg"}}})
			return
		}
		j(w, map[string]any{"results": []any{map[string]any{"kind": "ebook", "trackId": 2, "trackName": "Dune", "artistName": "Frank Herbert",
			"releaseDate": "2005-08-02T07:00:00Z", "artworkUrl100": "https://is1.mzstatic.com/x/100x100bb.jpg", "genres": []string{"Books", "Sci-Fi & Fantasy"}}}})
	})
	// Audible
	prod := map[string]any{"asin": "B002V1OF70", "title": "Dune", "authors": []any{map[string]string{"name": "Frank Herbert"}},
		"narrators": []any{map[string]string{"name": "Scott Brick"}}, "publisher_name": "Macmillan Audio", "release_date": "2007-05-28",
		"runtime_length_min": 1263, "publisher_summary": "<p>Audible summary.</p>", "product_images": map[string]string{"500": "https://m.media-amazon.com/dune500.jpg"},
		"series": []any{map[string]string{"title": "Dune", "sequence": "1"}}}
	mux.HandleFunc("/audible/1.0/catalog/products", func(w http.ResponseWriter, r *http.Request) { j(w, map[string]any{"products": []any{prod}}) })
	mux.HandleFunc("/audible/1.0/catalog/products/B002V1OF70", func(w http.ResponseWriter, r *http.Request) { j(w, map[string]any{"product": prod}) })
	// Audnexus
	mux.HandleFunc("/audnexus/books/B002V1OF70", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("region") != "uk" {
			t.Errorf("audnexus region = %q", r.URL.Query().Get("region"))
		}
		j(w, map[string]any{"asin": "B002V1OF70", "title": "Dune", "isbn": "", "language": "english",
			"genres": []any{map[string]string{"name": "Science Fiction & Fantasy", "type": "genre"}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func testEngine(t *testing.T, opts Options) *Engine {
	srv := fakeUpstream(t)
	ol := NewOpenLibrary()
	ol.BaseURL, ol.CoverURL = srv.URL+"/ol", "https://covers.openlibrary.org"
	gb := NewGoogleBooks("gkey")
	gb.BaseURL = srv.URL + "/gb"
	idb := NewISBNdb("ikey", "pro")
	idb.BaseURL = srv.URL + "/isbndb"
	hc := NewHardcover("Bearer htok")
	hc.BaseURL = srv.URL + "/hc"
	ap := NewAppleBooks()
	ap.BaseURL = srv.URL + "/apple"
	ap.http = newHTTP(0)
	au := NewAudible()
	au.BaseURL = srv.URL + "/audible"
	ax := NewAudnexus()
	ax.BaseURL = srv.URL + "/audnexus"
	return NewWithSources(opts, []Source{hc, gb, ol, idb, ap, au, ax})
}

func TestSearchMergesAcrossSources(t *testing.T) {
	e := testEngine(t, Options{Region: "uk"})
	res, errs := e.Search(context.Background(), Query{Title: "Dune", Author: "Frank Herbert", Kind: KindEbook}, nil)
	if len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	if len(res) == 0 {
		t.Fatal("no results")
	}
	top := res[0]
	if top.Title != "Dune" || top.ISBN13 != duneISBN {
		t.Fatalf("top = %+v", top)
	}
	for _, s := range []string{"hardcover", "googlebooks", "openlibrary", "isbndb"} {
		if top.IDs[s] == "" {
			t.Errorf("merged result missing %s id: %v", s, top.IDs)
		}
	}
	if top.Source != "hardcover" || top.SeriesName != "Dune" || top.SeriesPosition != "1" {
		t.Errorf("hardcover should lead: %+v", top)
	}
	if !strings.Contains(top.Description, "Paul Atreides") {
		t.Errorf("expected the long Google description, got %q", top.Description)
	}
	if top.Pages == 0 || top.Publisher == "" {
		t.Errorf("gaps not filled: pages=%d publisher=%q", top.Pages, top.Publisher)
	}
	for _, r := range res {
		if r.Kind == KindAudiobook {
			t.Errorf("audiobook leaked into ebook search: %+v", r)
		}
	}
}

func TestSearchByISBN(t *testing.T) {
	e := testEngine(t, Options{})
	res, _ := e.Search(context.Background(), Query{Title: "978-0-441-01359-3"}, []string{"isbndb", "openlibrary"})
	if len(res) != 1 || res[0].ISBN13 != duneISBN || len(res[0].Sources) != 2 {
		t.Fatalf("res = %+v", res)
	}
}

func TestAudiobookSearchAndLookup(t *testing.T) {
	e := testEngine(t, Options{Region: "uk"})
	res, _ := e.Search(context.Background(), Query{Title: "Dune", Kind: KindAudiobook}, nil)
	if len(res) == 0 || res[0].Source != "audible" || res[0].ASIN != "B002V1OF70" {
		t.Fatalf("res = %+v", res)
	}
	narr := false
	for _, p := range res[0].People {
		if p.Role == "narrator" && p.Name == "Scott Brick" {
			narr = true
		}
	}
	if !narr {
		t.Error("narrator missing")
	}
	b, err := e.Lookup(context.Background(), "audible", res[0].IDs, Query{Kind: KindAudiobook})
	if err != nil || b == nil {
		t.Fatalf("lookup: %v %v", b, err)
	}
	if b.RuntimeMinutes != 1263 || b.IDs["audnexus"] == "" || b.Language != "english" {
		t.Errorf("lookup not enriched: %+v", b)
	}
}

func TestLookupPrimaryWins(t *testing.T) {
	e := testEngine(t, Options{})
	b, err := e.Lookup(context.Background(), "hardcover", map[string]string{"hardcover": "312460", "isbn": duneISBN}, Query{Kind: KindEbook})
	if err != nil || b == nil {
		t.Fatal(err)
	}
	if b.Source != "hardcover" || b.Genres[0] != "Science Fiction" {
		t.Errorf("primary fields lost: %+v", b)
	}
	if b.Publisher == "" || b.Pages == 0 || b.IDs["googlebooks"] == "" {
		t.Errorf("not enriched via ISBN: %+v", b)
	}
	e2 := testEngine(t, Options{DisableEnrichment: true})
	b2, _ := e2.Lookup(context.Background(), "hardcover", map[string]string{"hardcover": "312460", "isbn": duneISBN}, Query{})
	if len(b2.Sources) != 1 {
		t.Errorf("enrichment should be off: %v", b2.Sources)
	}
}

func TestUnconfiguredSourcesSkipped(t *testing.T) {
	e := New(Options{EnabledSources: []string{"isbndb, hardcover"}})
	for _, s := range e.Sources() {
		if s.Enabled {
			t.Errorf("%s enabled without key", s.ID)
		}
	}
	res, errs := e.Search(context.Background(), Query{Title: "Dune"}, nil)
	if len(res) != 0 || len(errs) != 0 {
		t.Errorf("expected no calls: %v %v", res, errs)
	}
}

func TestAppleCoverUpscaled(t *testing.T) {
	b := NewAppleBooks().from(itunesItem{TrackID: 1, TrackName: "Dune: Deluxe Edition", ArtworkURL100: "https://x/100x100bb.jpg"})
	if b.CoverURL != "https://x/1200x1200bb.jpg" || b.Title != "Dune" || b.Subtitle != "Deluxe Edition" {
		t.Errorf("%+v", b)
	}
}

// Silo folds the author into the search text; the novel must outrank a
// study guide whose title holds the author's name.
func TestTextScoreSeparatesAuthor(t *testing.T) {
	novel := Book{Title: "Dune", People: []Person{{Name: "Frank Herbert", Role: "author"}}}
	guide := Book{Title: "Frank Herbert's Dune", People: []Person{{Name: "Tim O'Reilly", Role: "author"}}}
	q := Normalize(Query{Text: "Dune Frank Herbert"})
	if a, b := score(q, novel), score(q, guide); a <= b {
		t.Fatalf("novel %.2f should beat guide %.2f", a, b)
	}
	if q := Normalize(Query{Text: " 978-0-441-01359-3 "}); q.ISBN != "9780441013593" || q.Text != "" {
		t.Fatalf("isbn in text: %+v", q)
	}
}
