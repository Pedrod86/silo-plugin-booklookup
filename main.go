// Command plugin is the Book Lookup plugin for Silo: a metadata_provider.v1
// capability for ebook and audiobook libraries and an http_routes.v1 lookup
// page, both backed by the same multi-source engine.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
	"google.golang.org/protobuf/types/known/structpb"

	"silo-plugin-booklookup/books"
	"silo-plugin-booklookup/lookup"
)

// version is set at build time with -ldflags "-X main.version=...".
var version string

//go:embed manifest.json
var manifestJSON []byte

// capabilityID keys this plugin's own "source:id" handle in provider_ids.
const capabilityID = "book-lookup"

var engine atomic.Pointer[books.Engine]

func currentEngine() *books.Engine {
	if e := engine.Load(); e != nil {
		return e
	}
	e := books.New(books.Options{Region: "uk"})
	engine.CompareAndSwap(nil, e)
	return engine.Load()
}

// configure rebuilds the engine from the admin settings. The host calls it
// once per start and restarts the plugin when settings change.
var silo atomic.Pointer[lookup.Silo]

func currentSilo() *lookup.Silo { return silo.Load() }

func configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	var o books.Options
	s := &lookup.Silo{}
	for _, e := range entries {
		v := configString(e.GetValue())
		switch strings.TrimSpace(e.GetKey()) {
		case "silo_url":
			s.BaseURL = v
		case "silo_api_key":
			s.APIKey = v
		case "enabled_sources":
			if v != "" {
				o.EnabledSources = []string{v}
			}
		case "region":
			o.Region = v
		case "isbndb_api_key":
			o.ISBNdbKey = v
		case "isbndb_plan":
			o.ISBNdbPlan = v
		case "hardcover_api_key":
			o.HardcoverToken = v
		case "google_books_api_key":
			o.GoogleBooksKey = v
		case "fill_gaps":
			o.DisableEnrichment = strings.EqualFold(v, "off") || strings.EqualFold(v, "false")
		}
	}
	if o.Region == "" {
		o.Region = "uk"
	}
	engine.Store(books.New(o))
	silo.Store(s)
	return nil
}

func configString(s *structpb.Struct) string {
	if s == nil {
		return ""
	}
	if v, ok := s.GetFields()["value"]; ok {
		switch x := v.AsInterface().(type) {
		case string:
			return strings.TrimSpace(x)
		case bool:
			return strconv.FormatBool(x)
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	return ""
}

// ---------- metadata_provider.v1 ----------

type metadataServer struct {
	pluginv1.UnimplementedMetadataProviderServer
}

func (metadataServer) Search(ctx context.Context, req *pluginv1.SearchMetadataRequest) (*pluginv1.SearchMetadataResponse, error) {
	ids := stringMap(req.GetProviderIds())
	// Silo folds the item's author into Query ("Dune Frank Herbert"), so it
	// is searched as free text, not as a title.
	q := books.Query{
		Text:  req.GetQuery(),
		Year:  int(req.GetYear()),
		Kind:  books.ParseKind(req.GetItemType()),
		ISBN:  ids["isbn"],
		ASIN:  ids["asin"],
		Limit: 20,
	}
	if len(req.GetLanguage()) == 2 {
		q.Language = req.GetLanguage()
	}
	results, _ := currentEngine().Search(ctx, q, nil)
	resp := &pluginv1.SearchMetadataResponse{Results: make([]*pluginv1.ProviderSearchResult, 0, len(results))}
	for _, b := range results {
		pids, err := providerIDs(b)
		if err != nil {
			return nil, err
		}
		resp.Results = append(resp.Results, &pluginv1.ProviderSearchResult{
			ProviderId:    handle(b),
			ItemType:      req.GetItemType(),
			Title:         b.Title,
			OriginalTitle: b.Title,
			Year:          int32(b.Year),
			Overview:      b.Description,
			ProviderIds:   pids,
			ImageUrl:      b.CoverURL,
		})
	}
	return resp, nil
}

func (metadataServer) GetMetadata(ctx context.Context, req *pluginv1.GetMetadataRequest) (*pluginv1.GetMetadataResponse, error) {
	b, err := fetch(ctx, req.GetProviderId(), req.GetProviderIds(), req.GetItemType())
	if err != nil || b == nil {
		return &pluginv1.GetMetadataResponse{}, err
	}
	item, err := metadataItem(*b, req.GetItemType())
	if err != nil {
		return nil, err
	}
	return &pluginv1.GetMetadataResponse{Item: item}, nil
}

func (metadataServer) GetImages(ctx context.Context, req *pluginv1.GetImagesRequest) (*pluginv1.GetImagesResponse, error) {
	b, err := fetch(ctx, req.GetProviderId(), req.GetProviderIds(), req.GetItemType())
	if err != nil || b == nil || b.CoverURL == "" {
		return &pluginv1.GetImagesResponse{}, err
	}
	return &pluginv1.GetImagesResponse{Images: []*pluginv1.ImageRecord{{Kind: "poster", Url: b.CoverURL}}}, nil
}

// ResolveImageURL(s): covers are already absolute https URLs.
func (metadataServer) ResolveImageURL(_ context.Context, req *pluginv1.ResolveImageURLRequest) (*pluginv1.ResolveImageURLResponse, error) {
	return &pluginv1.ResolveImageURLResponse{Url: req.GetPath()}, nil
}

func (metadataServer) ResolveImageURLs(_ context.Context, req *pluginv1.ResolveImageURLsRequest) (*pluginv1.ResolveImageURLsResponse, error) {
	out := make(map[string]string, len(req.GetPaths()))
	for _, p := range req.GetPaths() {
		out[p] = p
	}
	return &pluginv1.ResolveImageURLsResponse{Urls: out}, nil
}

func fetch(ctx context.Context, providerID string, pids *structpb.Struct, itemType string) (*books.Book, error) {
	ids := stringMap(pids)
	primary := ""
	for _, h := range []string{providerID, ids[capabilityID]} {
		if src, id, ok := strings.Cut(strings.TrimSpace(h), ":"); ok && src != "" && id != "" {
			primary = src
			if ids[src] == "" {
				ids[src] = id
			}
			break
		}
	}
	return currentEngine().Lookup(ctx, primary, ids, books.Query{Kind: books.ParseKind(itemType)})
}

func handle(b books.Book) string {
	if b.Source != "" && b.SourceID != "" {
		return b.Source + ":" + b.SourceID
	}
	if b.ISBN13 != "" {
		return "isbn:" + b.ISBN13
	}
	return ""
}

func providerIDs(b books.Book) (*structpb.Struct, error) {
	m := map[string]any{}
	for k, v := range b.IDs {
		if k != "" && v != "" {
			m[k] = v
		}
	}
	if h := handle(b); h != "" {
		m[capabilityID] = h
	}
	return structpb.NewStruct(m)
}

func metadataItem(b books.Book, itemType string) (*pluginv1.MetadataItem, error) {
	pids, err := providerIDs(b)
	if err != nil {
		return nil, err
	}
	extra := map[string]any{}
	put := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			extra[k] = v
		}
	}
	put("subtitle", b.Subtitle)
	put("isbn", b.ISBN13)
	put("isbn10", b.ISBN10)
	put("asin", b.ASIN)
	put("publisher", b.Publisher)
	put("language", b.Language)
	put("series_name", b.SeriesName)
	put("series_position", b.SeriesPosition)
	put("published_date", b.PublishedDate)
	put("source", b.Source)
	if b.Pages > 0 {
		extra["page_count"] = float64(b.Pages)
	}
	if b.RuntimeMinutes > 0 {
		extra["runtime_minutes"] = float64(b.RuntimeMinutes)
	}
	var narrators []any
	for _, p := range b.People {
		if p.Role == "narrator" {
			narrators = append(narrators, p.Name)
		}
	}
	if len(narrators) > 0 {
		extra["narrators"] = narrators
	}
	meta, err := structpb.NewStruct(extra)
	if err != nil {
		return nil, err
	}
	item := &pluginv1.MetadataItem{
		ProviderId:       handle(b),
		ItemType:         itemType,
		Title:            b.Title,
		OriginalTitle:    b.Title,
		SortTitle:        sortTitle(b.Title),
		Year:             int32(b.Year),
		Overview:         b.Description,
		Tagline:          b.Subtitle,
		Genres:           b.Genres,
		ProviderIds:      pids,
		Metadata:         meta,
		Runtime:          int32(b.RuntimeMinutes),
		OriginalLanguage: b.Language,
		PosterPath:       b.CoverURL,
	}
	if b.Publisher != "" {
		item.Studios = []string{b.Publisher}
	}
	if len(b.PublishedDate) == 10 {
		item.ReleaseDate = b.PublishedDate
	}
	if b.Rating > 0 {
		if r, err := structpb.NewStruct(map[string]any{"community": b.Rating}); err == nil {
			item.Ratings = r
		}
	}
	for i, p := range b.People {
		role := p.Role
		if role == "" {
			role = "author"
		}
		item.People = append(item.People, &pluginv1.PersonRecord{Name: p.Name, Kind: role, SortOrder: int32(i)})
	}
	return item, nil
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

func stringMap(s *structpb.Struct) map[string]string {
	out := map[string]string{}
	for k, v := range s.GetFields() {
		switch x := v.AsInterface().(type) {
		case string:
			if x != "" {
				out[k] = x
			}
		case float64:
			out[k] = strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	return out
}

// ---------- http_routes.v1 ----------

type routesServer struct {
	pluginv1.UnimplementedHttpRoutesServer
	handler http.Handler
}

// Handle replays the host's request against the stdlib handler.
func (s routesServer) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	vals := url.Values{}
	for k, v := range req.GetQuery().GetFields() {
		switch x := v.AsInterface().(type) {
		case string:
			vals.Set(k, x)
		case bool:
			vals.Set(k, strconv.FormatBool(x))
		case float64:
			vals.Set(k, strconv.FormatFloat(x, 'f', -1, 64))
		case []any:
			for _, e := range x {
				if str, ok := e.(string); ok {
					vals.Add(k, str)
				}
			}
		}
	}
	path := req.GetPath()
	if p, q, ok := strings.Cut(path, "?"); ok { // some hosts pass the raw query in path
		path = p
		if extra, err := url.ParseQuery(q); err == nil {
			for k, v := range extra {
				if !vals.Has(k) {
					vals[k] = v
				}
			}
		}
	}
	method := req.GetMethod()
	if method == "" {
		method = http.MethodGet
	}
	u := &url.URL{Path: path, RawQuery: vals.Encode()}
	hr := httptest.NewRequest(method, u.String(), bytes.NewReader(req.GetBody())).WithContext(ctx)
	for k, v := range req.GetHeaders() {
		hr.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, hr)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	headers := map[string]string{}
	for k, v := range res.Header {
		headers[k] = strings.Join(v, ", ")
	}
	return &pluginv1.HandleHTTPResponse{StatusCode: int32(res.StatusCode), Headers: headers, Body: body}, nil
}

func main() {
	runtime.ServeManifestWithOptions(manifestJSON, version,
		runtime.CapabilityServers{
			MetadataProvider: metadataServer{},
			HttpRoutes:       routesServer{handler: &lookup.Handler{Engine: currentEngine, Silo: currentSilo}},
		},
		runtime.WithConfigure(configure),
	)
}
