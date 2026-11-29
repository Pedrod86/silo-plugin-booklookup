package lookup

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"silo-plugin-booklookup/books"
)

type fakeSource struct{}

func (fakeSource) ID() string          { return "openlibrary" }
func (fakeSource) Name() string        { return "Open Library" }
func (fakeSource) Kinds() []books.Kind { return []books.Kind{books.KindEbook} }
func (fakeSource) Configured() bool    { return true }
func (fakeSource) Search(_ context.Context, q books.Query) ([]books.Book, error) {
	return []books.Book{{Source: "openlibrary", SourceID: "OL1W", Title: q.Title, ISBN13: "9780441013593"}}, nil
}
func (fakeSource) Fetch(_ context.Context, id string, _ books.Query) (*books.Book, error) {
	return &books.Book{Source: "openlibrary", SourceID: id, Title: "Dune"}, nil
}

func TestHandler(t *testing.T) {
	e := books.NewWithSources(books.Options{}, []books.Source{fakeSource{}})
	h := &Handler{Engine: func() *books.Engine { return e }}
	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	for _, p := range []string{"/booklookup", "/api/v2/plugin-content/plugins/7/booklookup/"} {
		if r := get(p); r.Code != 200 || !strings.Contains(r.Body.String(), "Book Lookup") {
			t.Errorf("%s: %d", p, r.Code)
		}
	}
	r := get("/booklookup/api/search?q=Dune&type=ebook")
	var out struct {
		Results []books.Book `json:"results"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || len(out.Results) != 1 || out.Results[0].IDs["isbn"] != "9780441013593" {
		t.Fatalf("search: %d %s", r.Code, r.Body)
	}
	if r := get("/booklookup/api/item?primary=openlibrary&openlibrary=OL1W"); r.Code != 200 || !strings.Contains(r.Body.String(), `"Dune"`) {
		t.Errorf("item: %d %s", r.Code, r.Body)
	}
	if r := get("/booklookup/api/item"); r.Code != 404 {
		t.Errorf("empty item: %d", r.Code)
	}
	if r := get("/booklookup/api/sources"); !strings.Contains(r.Body.String(), `"openlibrary"`) {
		t.Errorf("sources: %s", r.Body)
	}
}
