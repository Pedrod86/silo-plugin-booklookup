// Package lookup serves the Book Lookup page and its JSON API.
package lookup

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	// Silo reaches the Silo server's API, for grabbing metadata into the
	// library. Nil or unconfigured leaves the page lookup-only.
	Silo func() *Silo
}

// CapabilityID keys the plugin's own "source:id" handle in provider IDs; it
// must match the metadata provider's capability ID in the manifest.
const CapabilityID = "book-lookup"

const (
	headerUserRole  = "X-Silo-User-Role"
	headerProfileID = "X-Silo-Profile-Id"
)

func isAdmin(r *http.Request) bool { return strings.EqualFold(r.Header.Get(headerUserRole), "admin") }

func (h *Handler) silo() *Silo {
	if h.Silo == nil {
		return nil
	}
	return h.Silo()
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The host may pass the full mounted path or only the route path; route
	// on whatever follows our prefix.
	p := r.URL.Path
	if i := strings.Index(p, Prefix); i >= 0 {
		p = p[i+len(Prefix):]
	}
	p = "/" + strings.Trim(p, "/")
	if r.Method == http.MethodPost && p == "/api/apply" {
		h.apply(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	switch p {
	case "/api/me":
		writeJSON(w, http.StatusOK, map[string]any{"admin": isAdmin(r), "library": h.silo().Configured()})
	case "/api/library":
		h.library(w, r)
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

// library lists books in the Silo library matching q, for picking which one
// a lookup result's metadata goes to. Admins only, as applying is.
func (h *Handler) library(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only admins can change library metadata"})
		return
	}
	s := h.silo()
	if !s.Configured() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": ErrNotConfigured.Error()})
		return
	}
	v := r.URL.Query()
	q := limitLen(v.Get("q"), 200)
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "type part of a title to search your library"})
		return
	}
	list, err := s.SearchLibrary(r.Context(), q, v.Get("type"), strings.TrimSpace(r.Header.Get(headerProfileID)))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

type applyRequest struct {
	ContentID string            `json:"content_id"`
	Source    string            `json:"source"`
	SourceID  string            `json:"source_id"`
	ISBN13    string            `json:"isbn13"`
	ASIN      string            `json:"asin"`
	Kind      string            `json:"kind"`
	IDs       map[string]string `json:"ids"`
}

// ApplyProviderIDs are the provider IDs that point Silo at this lookup result:
// the plugin's own handle plus every source ID, ISBN and ASIN it has.
func ApplyProviderIDs(a applyRequest) map[string]string {
	ids := map[string]string{}
	allowed := map[string]bool{"isbn": true, "asin": true}
	for _, k := range books.AllSourceIDs {
		allowed[k] = true
	}
	for k, v := range a.IDs {
		k = strings.ToLower(strings.TrimSpace(k))
		if v = limitLen(v, 100); v != "" && allowed[k] {
			ids[k] = v
		}
	}
	if a.ISBN13 != "" && ids["isbn"] == "" {
		ids["isbn"] = limitLen(a.ISBN13, 20)
	}
	if a.ASIN != "" && ids["asin"] == "" {
		ids["asin"] = limitLen(a.ASIN, 20)
	}
	src, sid := strings.TrimSpace(a.Source), limitLen(a.SourceID, 100)
	switch {
	case src != "" && sid != "" && allowed[src]:
		ids[CapabilityID] = src + ":" + sid
	case ids["isbn"] != "":
		ids[CapabilityID] = "isbn:" + ids["isbn"]
	}
	return ids
}

// apply puts a lookup result onto one library book. It links the book to
// the result's IDs (Silo's match apply), then writes the result's details
// straight onto the item and uploads its cover, so the book shows what the
// admin picked even if another provider in the library's chain would win.
func (h *Handler) apply(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only admins can change library metadata"})
		return
	}
	s := h.silo()
	if !s.Configured() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": ErrNotConfigured.Error()})
		return
	}
	var a applyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&a); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	a.ContentID = limitLen(a.ContentID, 512)
	if a.ContentID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "pick a book from your library"})
		return
	}
	ids := ApplyProviderIDs(a)
	if ids[CapabilityID] == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "this result has no ID Silo can use"})
		return
	}

	// Load the full record here rather than trusting what the page sent.
	lookupIDs := map[string]string{}
	for k, v := range ids {
		if k != CapabilityID {
			lookupIDs[k] = v
		}
	}
	if a.Source != "" && a.SourceID != "" {
		lookupIDs[a.Source] = limitLen(a.SourceID, 100)
	}
	b, err := h.Engine().Lookup(r.Context(), a.Source, lookupIDs, books.Query{Kind: books.ParseKind(a.Kind)})
	if err != nil || b == nil {
		msg := "couldn't load this book's details from the sources; try again"
		if err != nil {
			msg += ": " + err.Error()
		}
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
		return
	}

	contentID := a.ContentID
	var warnings []string
	refused := func(err error) bool {
		var ae *apiError
		return errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden)
	}

	// 1. Link the IDs, so later refreshes keep this match.
	if id, _, err := s.ApplyMatch(r.Context(), contentID, ids); err != nil {
		if refused(err) {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": errKeyRefused.Error()})
			return
		}
		warnings = append(warnings, "Silo couldn't link the book's IDs ("+err.Error()+"); the details were still written")
	} else if id != "" {
		contentID = id
	}

	// 2. Write the details.
	edit, fields := EditFromBook(*b)
	if len(fields) > 0 {
		if err := s.UpdateMetadata(r.Context(), contentID, edit); err != nil {
			if refused(err) {
				err = errKeyRefused
			}
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "couldn't write the details: " + err.Error()})
			return
		}
	}

	// 3. The cover.
	cover := false
	if b.CoverURL != "" {
		img, err := s.DownloadCover(r.Context(), b.CoverURL)
		if err == nil {
			err = s.UploadPoster(r.Context(), contentID, img)
		}
		if err != nil {
			warnings = append(warnings, "cover not updated: "+err.Error())
		} else {
			cover = true
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"content_id": contentID,
		"updated":    len(fields) > 0 || cover,
		"fields":     fields,
		"cover":      cover,
		"title":      b.Title,
		"warnings":   warnings,
	})
}

var errKeyRefused = errors.New("Silo refused the API key: it must belong to an admin account and not be limited to other scopes")

// EditFromBook turns a lookup result into Silo's metadata edit and lists the
// fields it sets.
func EditFromBook(b books.Book) (MetadataEdit, []string) {
	var e MetadataEdit
	var fields []string
	str := func(dst **string, v, name string) {
		if v = strings.TrimSpace(v); v != "" {
			*dst = &v
			fields = append(fields, name)
		}
	}
	str(&e.Title, b.Title, "title")
	if e.Title != nil {
		st := sortTitle(*e.Title)
		e.SortTitle = &st
	}
	str(&e.Overview, b.Description, "description")
	str(&e.Tagline, b.Subtitle, "subtitle")
	if b.Year > 0 {
		y := b.Year
		e.Year = &y
		fields = append(fields, "year")
	}
	if b.RuntimeMinutes > 0 {
		m := b.RuntimeMinutes
		e.Runtime = &m
		fields = append(fields, "runtime")
	}
	if len(b.Genres) > 0 {
		g := append([]string(nil), b.Genres...)
		e.Genres = &g
		fields = append(fields, "genres")
	}
	if p := strings.TrimSpace(b.Publisher); p != "" {
		st := []string{p}
		e.Studios = &st
		fields = append(fields, "publisher")
	}
	if d := strings.TrimSpace(b.PublishedDate); len(d) == 10 {
		if _, err := time.Parse(time.DateOnly, d); err == nil {
			e.ReleaseDate = &d
			fields = append(fields, "release date")
		}
	}
	if len(fields) > 0 {
		m := "matched"
		e.Status = &m
	}
	return e, fields
}

func sortTitle(t string) string {
	lt := strings.ToLower(t)
	for _, a := range []string{"the ", "a ", "an "} {
		if strings.HasPrefix(lt, a) {
			return strings.TrimSpace(t[len(a):]) + ", " + strings.TrimSpace(t[:len(a)])
		}
	}
	return t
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
