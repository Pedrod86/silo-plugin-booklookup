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

func TestGrabMetadata(t *testing.T) {
	var applied map[string]any
	var auth, profile string
	silo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/catalog":
			profile = r.Header.Get("X-Profile-Id")
			if r.URL.Query().Get("type") != "ebook" || r.URL.Query().Get("q") != "Dune" {
				t.Errorf("catalog query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"items":[{"content_id":"ebook:dune","title":"Dune","authors":["Frank Herbert"],"type":"ebook"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/admin/items/ebook:dune/match/apply":
			_ = json.NewDecoder(r.Body).Decode(&applied)
			_, _ = w.Write([]byte(`{"content_id":"ebook:dune","updated":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer silo.Close()
	e := books.NewWithSources(books.Options{}, []books.Source{fakeSource{}})
	s := &Silo{BaseURL: silo.URL, APIKey: "sa_test"}
	h := &Handler{Engine: func() *books.Engine { return e }, Silo: func() *Silo { return s }}
	do := func(method, path, body string, admin bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if admin {
			req.Header.Set("X-Silo-User-Role", "admin")
			req.Header.Set("X-Silo-Profile-Id", "3")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if r := do(http.MethodGet, "/booklookup/api/me", "", true); !strings.Contains(r.Body.String(), `"library":true`) {
		t.Errorf("me: %s", r.Body)
	}
	if r := do(http.MethodGet, "/booklookup/api/library?q=Dune&type=ebook", "", false); r.Code != http.StatusForbidden {
		t.Errorf("library as viewer: %d", r.Code)
	}
	r := do(http.MethodGet, "/booklookup/api/library?q=Dune&type=ebook", "", true)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"ebook:dune"`) || auth != "Bearer sa_test" || profile != "3" {
		t.Fatalf("library: %d %s auth=%q profile=%q", r.Code, r.Body, auth, profile)
	}
	body := `{"content_id":"ebook:dune","source":"openlibrary","source_id":"OL1W","isbn13":"9780441013593","ids":{"openlibrary":"OL1W","bogus":"x"}}`
	if r := do(http.MethodPost, "/booklookup/api/apply", body, false); r.Code != http.StatusForbidden {
		t.Errorf("apply as viewer: %d", r.Code)
	}
	if r := do(http.MethodPost, "/booklookup/api/apply", body, true); r.Code != 200 || !strings.Contains(r.Body.String(), `"updated":true`) {
		t.Fatalf("apply: %d %s", r.Code, r.Body)
	}
	ids, _ := applied["provider_ids"].(map[string]any)
	if ids["book-lookup"] != "openlibrary:OL1W" || ids["isbn"] != "9780441013593" || ids["openlibrary"] != "OL1W" || ids["bogus"] != nil {
		t.Errorf("provider ids: %v", ids)
	}
	h.Silo = func() *Silo { return &Silo{} }
	if r := do(http.MethodPost, "/booklookup/api/apply", body, true); r.Code != http.StatusServiceUnavailable {
		t.Errorf("apply without key: %d", r.Code)
	}
}
