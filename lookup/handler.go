// Package lookup serves the Book Lookup page and its JSON API.
package lookup

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"silo-plugin-booklookup/books"
)

//go:embed index.html
var indexHTML []byte

// Prefix is the path segment every route lives under.
const Prefix = "/booklookup"

// Handler serves the page and API. Engine is read on every request so a
// reconfigured engine takes effect immediately.
type Handler struct {
	Engine func() *books.Engine
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The host may pass the full mounted path or only the route path; route
	// on whatever follows our prefix.
	p := r.URL.Path
	if i := strings.Index(p, Prefix); i >= 0 {
		p = p[i+len(Prefix):]
	}
	p = "/" + strings.Trim(p, "/")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	switch p {
	case "/", "/index.html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(indexHTML)
	case "/api/sources":
		e := h.Engine()
		writeJSON(w, http.StatusOK, map[string]any{"sources": e.Sources(), "region": e.Region()})
	case "/api/search":
		h.search(w, r)
	case "/api/item":
		h.item(w, r)
	case "/healthz":
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	year, _ := strconv.Atoi(v.Get("year"))
	limit, _ := strconv.Atoi(v.Get("limit"))
	q := books.Query{
		Title:  limitLen(v.Get("q"), 300),
		Author: limitLen(v.Get("author"), 200),
		ISBN:   v.Get("isbn"),
		ASIN:   v.Get("asin"),
		Year:   year,
		Kind:   books.ParseKind(v.Get("type")),
		Region: v.Get("region"),
		Limit:  limit,
	}
	var only []string
	if s := v.Get("sources"); s != "" {
		only = strings.Split(s, ",")
	}
	res, errs := h.Engine().Search(r.Context(), q, only)
	if res == nil {
		res = []books.Book{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": res, "errors": errs})
}

func (h *Handler) item(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	ids := map[string]string{}
	for _, k := range append([]string{"isbn", "asin"}, books.AllSourceIDs...) {
		if val := strings.TrimSpace(v.Get(k)); val != "" {
			ids[k] = limitLen(val, 100)
		}
	}
	primary := v.Get("primary")
	b, err := h.Engine().Lookup(r.Context(), primary, ids, books.Query{Kind: books.ParseKind(v.Get("type")), Region: v.Get("region")})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if b == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no record found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": b})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func limitLen(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}
