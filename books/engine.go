package books

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
)

// Options configures the engine. Empty values use defaults.
type Options struct {
	EnabledSources    []string // source IDs; empty = all configured sources
	ISBNdbKey         string
	ISBNdbPlan        string // basic | premium | pro
	GoogleBooksKey    string
	HardcoverToken    string
	Region            string // us, uk, ca, au, de ... (Audible / Apple storefront)
	DisableEnrichment bool   // GetMetadata uses only the chosen source
	Timeout           time.Duration
}

// Engine fans requests out to every enabled source and merges the results.
type Engine struct {
	opts    Options
	sources []Source
	byID    map[string]Source
}

// SourceInfo describes a source for the lookup page.
type SourceInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kinds      []Kind `json:"kinds"`
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	NeedsKey   bool   `json:"needs_key"`
}

// AllSourceIDs lists every source in default priority order.
var AllSourceIDs = []string{"hardcover", "googlebooks", "openlibrary", "isbndb", "apple", "audible", "audnexus"}

// New builds an engine from options.
func New(o Options) *Engine {
	if o.Timeout <= 0 {
		o.Timeout = 12 * time.Second
	}
	if strings.TrimSpace(o.Region) == "" {
		o.Region = "us"
	}
	all := []Source{
		NewHardcover(o.HardcoverToken),
		NewGoogleBooks(o.GoogleBooksKey),
		NewOpenLibrary(),
		NewISBNdb(o.ISBNdbKey, o.ISBNdbPlan),
		NewAppleBooks(),
		NewAudible(),
		NewAudnexus(),
	}
	return NewWithSources(o, all)
}

// NewWithSources is New with explicit sources (tests).
func NewWithSources(o Options, all []Source) *Engine {
	if o.Timeout <= 0 {
		o.Timeout = 12 * time.Second
	}
	e := &Engine{opts: o, byID: map[string]Source{}}
	enabled := map[string]bool{}
	for _, v := range o.EnabledSources {
		for _, p := range strings.Split(v, ",") {
			if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
				enabled[p] = true
			}
		}
	}
	for _, s := range all {
		e.byID[s.ID()] = s
		if len(enabled) == 0 || enabled[s.ID()] {
			e.sources = append(e.sources, s)
		}
	}
	return e
}

// Region returns the configured storefront region.
func (e *Engine) Region() string { return e.opts.Region }

// Sources describes all known sources.
func (e *Engine) Sources() []SourceInfo {
	active := map[string]bool{}
	for _, s := range e.sources {
		active[s.ID()] = true
	}
	var out []SourceInfo
	for _, id := range AllSourceIDs {
		s := e.byID[id]
		if s == nil {
			continue
		}
		out = append(out, SourceInfo{
			ID: s.ID(), Name: s.Name(), Kinds: s.Kinds(),
			Configured: s.Configured(), Enabled: active[id] && s.Configured(),
			NeedsKey: id == "isbndb" || id == "hardcover",
		})
	}
	return out
}

func (e *Engine) active(only []string, k Kind) []Source {
	want := map[string]bool{}
	for _, id := range only {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	var out []Source
	for _, s := range e.sources {
		if !s.Configured() || !supports(s, k) {
			continue
		}
		if len(want) > 0 && !want[s.ID()] {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Normalize fills ISBN/ASIN when the title field holds one.
func Normalize(q Query) Query {
	q.Title, q.Author, q.Text = strings.TrimSpace(q.Title), strings.TrimSpace(q.Author), strings.Join(strings.Fields(q.Text), " ")
	if q.ISBN == "" && LooksLikeISBN(q.Text) {
		q.ISBN, q.Text = NormalizeISBN(q.Text), ""
	}
	if q.ASIN == "" && LooksLikeASIN(q.Text) {
		q.ASIN, q.Text = strings.ToUpper(q.Text), ""
	}
	if q.ISBN == "" && LooksLikeISBN(q.Title) {
		q.ISBN, q.Title = NormalizeISBN(q.Title), ""
	}
	if q.ASIN == "" && LooksLikeASIN(q.Title) {
		q.ASIN, q.Title = strings.ToUpper(q.Title), ""
	}
	q.ISBN = NormalizeISBN(q.ISBN)
	if q.Region == "" {
		q.Region = "us"
	}
	return q
}

// Search queries every enabled source (or only those listed) in parallel and
// returns merged, ranked results plus per-source error messages.
func (e *Engine) Search(ctx context.Context, q Query, only []string) ([]Book, map[string]string) {
	if q.Region == "" {
		q.Region = e.opts.Region
	}
	q = Normalize(q)
	errs := map[string]string{}
	if q.Title == "" && q.Author == "" && q.Text == "" && q.ISBN == "" && q.ASIN == "" {
		return nil, errs
	}
	ctx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()

	type res struct {
		id    string
		books []Book
		err   error
	}
	srcs := e.active(only, q.Kind)
	ch := make(chan res, len(srcs))
	for _, s := range srcs {
		go func(s Source) {
			b, err := s.Search(ctx, q)
			ch <- res{s.ID(), b, err}
		}(s)
	}
	var all []Book
	for range srcs {
		r := <-ch
		if r.err != nil {
			if !errors.Is(r.err, ErrNotConfigured) {
				errs[r.id] = r.err.Error()
				log.Printf("booklookup: %s search: %v", r.id, r.err)
			}
			continue
		}
		for i, b := range r.books {
			if b.Title == "" {
				continue
			}
			if q.Kind != KindAny && b.Kind != KindAny && b.Kind != q.Kind {
				continue
			}
			b.Score = score(q, b) - float64(i)*0.01 // keep upstream order as a tiebreak
			all = append(all, b)
		}
	}
	merged := mergeAll(all, priority(q.Kind))
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Score > merged[j].Score })
	limit := q.Limit
	if limit <= 0 {
		limit = 25
	}
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, errs
}

// Lookup loads full metadata for one item. ids maps source IDs (and "isbn",
// "asin") to identifiers. primary names the source the user picked; its
// fields win. Other sources fill gaps unless enrichment is disabled.
func (e *Engine) Lookup(ctx context.Context, primary string, ids map[string]string, q Query) (*Book, error) {
	if q.Region == "" {
		q.Region = e.opts.Region
	}
	ctx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()

	isbn := NormalizeISBN(ids["isbn"])
	asin := strings.ToUpper(strings.TrimSpace(ids["asin"]))

	type job struct {
		src  Source
		kind string // id | isbn | asin
		key  string
	}
	var jobs []job
	planned := map[string]bool{}
	add := func(s Source, kind, key string) {
		if s == nil || !s.Configured() || key == "" || planned[s.ID()] {
			return
		}
		planned[s.ID()] = true
		jobs = append(jobs, job{s, kind, key})
	}
	if p := e.byID[primary]; p != nil {
		add(p, "id", ids[primary])
	}
	enrich := !e.opts.DisableEnrichment || len(jobs) == 0
	if enrich {
		for _, s := range e.sources {
			add(s, "id", ids[s.ID()])
		}
		for _, s := range e.sources {
			if !supports(s, q.Kind) {
				continue
			}
			if _, ok := s.(ASINFetcher); ok && asin != "" {
				add(s, "asin", asin)
			}
			if _, ok := s.(ISBNFetcher); ok && isbn != "" {
				add(s, "isbn", isbn)
			}
		}
	}
	if len(jobs) == 0 {
		return nil, nil
	}

	results := make([]*Book, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j job) {
			defer wg.Done()
			var b *Book
			var err error
			switch j.kind {
			case "isbn":
				b, err = j.src.(ISBNFetcher).FetchISBN(ctx, j.key, q)
			case "asin":
				b, err = j.src.(ASINFetcher).FetchASIN(ctx, j.key, q)
			default:
				b, err = j.src.Fetch(ctx, j.key, q)
			}
			if err != nil && !errors.Is(err, ErrNotConfigured) {
				log.Printf("booklookup: %s fetch %s %s: %v", j.src.ID(), j.kind, j.key, err)
			}
			if b != nil && b.Title != "" {
				if b.Source == "" {
					b.Source = j.src.ID()
				}
				if b.SourceID == "" && j.kind == "id" {
					b.SourceID = j.key
				}
				results[i] = b
			}
		}(i, j)
	}
	wg.Wait()

	var base *Book
	var rest []Book
	for i, r := range results {
		if r == nil {
			continue
		}
		if base == nil && (jobs[i].src.ID() == primary || primary == "") {
			base = r
			continue
		}
		rest = append(rest, *r)
	}
	if base == nil {
		if len(rest) == 0 {
			return nil, nil
		}
		base, rest = &rest[0], rest[1:]
	}
	out := cloneWithIDs(*base)
	sort.SliceStable(rest, func(i, j int) bool {
		return rankOf(priority(q.Kind), rest[i].Source) < rankOf(priority(q.Kind), rest[j].Source)
	})
	for _, r := range rest {
		// ISBN/ASIN lookups can return a different edition or a wrong match;
		// only take them when the title agrees.
		if similarity(normKey(out.Title), normKey(r.Title)) < 0.5 {
			continue
		}
		mergeInto(&out, r)
	}
	if isbn != "" && out.ISBN13 == "" {
		out.ISBN13 = isbn
	}
	if asin != "" && out.ASIN == "" {
		out.ASIN = asin
	}
	finish(&out)
	return &out, nil
}

// ---------- ranking and merging ----------

func priority(k Kind) []string {
	if k == KindAudiobook {
		return []string{"audible", "audnexus", "apple", "hardcover", "googlebooks", "openlibrary", "isbndb"}
	}
	return []string{"hardcover", "googlebooks", "openlibrary", "isbndb", "apple", "audible", "audnexus"}
}

func rankOf(order []string, id string) int {
	for i, v := range order {
		if v == id {
			return i
		}
	}
	return len(order)
}

func score(q Query, b Book) float64 {
	s := 0.0
	if q.ISBN != "" && b.ISBN13 == q.ISBN {
		s += 3
	}
	if q.ASIN != "" && strings.EqualFold(b.ASIN, q.ASIN) {
		s += 3
	}
	if q.Title != "" {
		s += 2 * similarity(normKey(q.Title), normKey(b.Title))
	}
	if q.Text != "" && q.Title == "" && q.Author == "" {
		s += textScore(q.Text, b)
	}
	if q.Author != "" {
		best := 0.0
		for _, a := range b.Authors() {
			if v := similarity(normKey(q.Author), normKey(a)); v > best {
				best = v
			}
		}
		s += best
	}
	if q.Year > 0 && b.Year > 0 {
		switch d := q.Year - b.Year; {
		case d == 0:
			s += 0.5
		case d >= -1 && d <= 1:
			s += 0.25
		}
	}
	if b.CoverURL != "" {
		s += 0.1
	}
	if b.Description != "" {
		s += 0.1
	}
	return s
}

// textScore scores a record against free text holding a title and maybe an
// author ("Dune Frank Herbert"). Words of the record's author names count
// toward the author; the rest of the text is compared with its title, so the
// study guide "Frank Herbert's Dune" ranks below the novel "Dune".
func textScore(text string, b Book) float64 {
	words := strings.Fields(normKey(text))
	author := map[string]bool{}
	for _, a := range b.Authors() {
		for _, w := range strings.Fields(normKey(a)) {
			author[w] = true
		}
	}
	var rest []string
	matched := false
	for _, w := range words {
		if author[w] {
			matched = true
			continue
		}
		rest = append(rest, w)
	}
	s := 0.0
	if len(rest) > 0 {
		s += 2 * similarity(strings.Join(rest, " "), normKey(b.Title))
	} else {
		s += 2 * similarity(strings.Join(words, " "), normKey(b.Title))
	}
	if matched {
		s += 1
	}
	return s
}

// similarity is word-level Jaccard overlap of two normalised strings.
func similarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	wa, wb := strings.Fields(a), strings.Fields(b)
	set := map[string]int{}
	for _, w := range wa {
		set[w] |= 1
	}
	for _, w := range wb {
		set[w] |= 2
	}
	both := 0
	for _, v := range set {
		if v == 3 {
			both++
		}
	}
	return float64(both) / float64(len(set))
}

func lastName(name string) string {
	f := strings.Fields(normKey(name))
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// matchKeys returns the identities used to find an existing cluster for b.
// A record with a known kind never joins a cluster of the other kind by title.
func matchKeys(b Book) []string {
	keys := clusterKeys(b)
	if b.Kind == KindAny {
		return keys
	}
	out := keys[:0:0]
	for _, k := range keys {
		if !strings.HasSuffix(k, "|any") {
			out = append(out, k)
		}
	}
	return out
}

// clusterKeys returns the identities a cluster is registered under.
func clusterKeys(b Book) []string {
	var keys []string
	if b.ISBN13 != "" {
		keys = append(keys, "isbn:"+b.ISBN13)
	}
	if b.ASIN != "" {
		keys = append(keys, "asin:"+strings.ToUpper(b.ASIN))
	}
	if t := normKey(b.Title); t != "" {
		a := ""
		if as := b.Authors(); len(as) > 0 {
			a = lastName(as[0])
		}
		kind := string(b.Kind)
		if kind == "" {
			kind = "any"
		}
		keys = append(keys, "ta:"+t+"|"+a+"|"+kind)
		if kind != "any" {
			keys = append(keys, "ta:"+t+"|"+a+"|any")
		}
	}
	return keys
}

func mergeAll(in []Book, order []string) []Book {
	// Highest-priority source first so its fields win.
	sort.SliceStable(in, func(i, j int) bool {
		return rankOf(order, in[i].Source) < rankOf(order, in[j].Source)
	})
	var out []Book
	index := map[string]int{}
	for _, b := range in {
		at := -1
		for _, k := range matchKeys(b) {
			if i, ok := index[k]; ok {
				at = i
				break
			}
		}
		if at < 0 {
			out = append(out, cloneWithIDs(b))
			at = len(out) - 1
		} else {
			mergeInto(&out[at], b)
			if b.Score > out[at].Score {
				out[at].Score = b.Score
			}
		}
		for _, k := range clusterKeys(out[at]) {
			index[k] = at
		}
	}
	for i := range out {
		finish(&out[i])
		out[i].Score += 0.05 * float64(len(out[i].Sources)) // agreement across sources
	}
	return out
}

func cloneWithIDs(b Book) Book {
	c := b
	c.IDs = map[string]string{}
	for k, v := range b.IDs {
		c.IDs[k] = v
	}
	if b.Source != "" && b.SourceID != "" {
		c.IDs[b.Source] = b.SourceID
	}
	c.Sources = nil
	if b.Source != "" {
		c.Sources = []string{b.Source}
	}
	c.People = append([]Person(nil), b.People...)
	c.Genres = append([]string(nil), b.Genres...)
	return c
}

// mergeInto fills empty fields of dst from src and unions IDs.
func mergeInto(dst *Book, src Book) {
	if src.Source != "" && src.SourceID != "" {
		if _, ok := dst.IDs[src.Source]; !ok {
			dst.IDs[src.Source] = src.SourceID
		}
	}
	for k, v := range src.IDs {
		if _, ok := dst.IDs[k]; !ok {
			dst.IDs[k] = v
		}
	}
	if src.Source != "" {
		found := false
		for _, s := range dst.Sources {
			if s == src.Source {
				found = true
			}
		}
		if !found {
			dst.Sources = append(dst.Sources, src.Source)
		}
	}
	fill := func(d *string, s string) {
		if strings.TrimSpace(*d) == "" {
			*d = s
		}
	}
	fill(&dst.Subtitle, src.Subtitle)
	fill(&dst.Publisher, src.Publisher)
	fill(&dst.ISBN13, src.ISBN13)
	fill(&dst.ISBN10, src.ISBN10)
	fill(&dst.ASIN, src.ASIN)
	fill(&dst.Language, src.Language)
	fill(&dst.SeriesName, src.SeriesName)
	fill(&dst.URL, src.URL)
	if dst.SeriesPosition == "" && strings.EqualFold(dst.SeriesName, src.SeriesName) {
		dst.SeriesPosition = src.SeriesPosition
	}
	if dst.Kind == KindAny {
		dst.Kind = src.Kind
	}
	if len(src.PublishedDate) > len(dst.PublishedDate) && (dst.PublishedDate == "" || strings.HasPrefix(src.PublishedDate, dst.PublishedDate)) {
		dst.PublishedDate = src.PublishedDate
	}
	if dst.Year == 0 {
		dst.Year = src.Year
	}
	// A short blurb (e.g. Open Library's first sentence) loses to a full one.
	if len(src.Description) > len(dst.Description)*2 && len(dst.Description) < 300 {
		dst.Description = src.Description
	}
	if dst.Pages == 0 {
		dst.Pages = src.Pages
	}
	if dst.RuntimeMinutes == 0 {
		dst.RuntimeMinutes = src.RuntimeMinutes
	}
	if dst.CoverURL == "" {
		dst.CoverURL = src.CoverURL
	}
	if dst.Rating == 0 && src.Rating > 0 {
		dst.Rating, dst.RatingCount = src.Rating, src.RatingCount
	}
	if len(dst.Genres) < 3 {
		dst.Genres = uniqStrings(append(dst.Genres, src.Genres...))
	}
	// Add roles the primary lacks (e.g. narrators from Audible).
	have := map[string]bool{}
	for _, p := range dst.People {
		have[strings.ToLower(p.Name)+"|"+p.Role] = true
	}
	roles := map[string]bool{}
	for _, p := range dst.People {
		roles[p.Role] = true
	}
	for _, p := range src.People {
		if !roles[p.Role] && !have[strings.ToLower(p.Name)+"|"+p.Role] {
			dst.People = append(dst.People, p)
		}
	}
}

func finish(b *Book) {
	if b.IDs == nil {
		b.IDs = map[string]string{}
	}
	if b.ISBN13 != "" {
		b.IDs["isbn"] = b.ISBN13
		if b.ISBN10 == "" {
			b.ISBN10 = ISBN10(b.ISBN13)
		}
	}
	if b.ASIN != "" {
		b.IDs["asin"] = b.ASIN
	}
	if b.Year == 0 {
		b.Year = parseYear(b.PublishedDate)
	}
	if len(b.Genres) > 10 {
		b.Genres = b.Genres[:10]
	}
}
