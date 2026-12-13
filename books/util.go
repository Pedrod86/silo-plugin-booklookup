package books

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const userAgent = "silo-plugin-booklookup/1.0 (+https://github.com/Silo-Server)"

// maxBody caps upstream response sizes.
const maxBody = 8 << 20

// ErrNotConfigured is returned by sources that need a key that is missing.
var ErrNotConfigured = errors.New("source not configured")

// StatusError is a non-2xx upstream response.
type StatusError struct {
	Code int
	URL  string
}

func (e *StatusError) Error() string { return fmt.Sprintf("upstream returned HTTP %d", e.Code) }

type httpDoer struct {
	client  *http.Client
	limiter *rateLimiter
}

func newHTTP(perSecond float64) *httpDoer {
	return &httpDoer{
		client:  &http.Client{Timeout: 15 * time.Second},
		limiter: newRateLimiter(perSecond),
	}
}

// getJSON GETs url and decodes into out. A 404 returns (false, nil).
func (h *httpDoer) getJSON(ctx context.Context, url string, headers map[string]string, out any) (bool, error) {
	return h.doJSON(ctx, http.MethodGet, url, headers, nil, out)
}

func (h *httpDoer) doJSON(ctx context.Context, method, url string, headers map[string]string, body io.Reader, out any) (bool, error) {
	if err := h.limiter.wait(ctx); err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return false, &StatusError{Code: resp.StatusCode, URL: url}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return false, fmt.Errorf("decode response: %w", err)
	}
	return true, nil
}

// rateLimiter spaces requests to at most n per second (0 = unlimited).
type rateLimiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newRateLimiter(perSecond float64) *rateLimiter {
	if perSecond <= 0 {
		return &rateLimiter{}
	}
	return &rateLimiter{interval: time.Duration(float64(time.Second) / perSecond)}
}

func (r *rateLimiter) wait(ctx context.Context) error {
	if r == nil || r.interval == 0 {
		return nil
	}
	r.mu.Lock()
	now := time.Now()
	at := r.next
	if at.Before(now) {
		at = now
	}
	r.next = at.Add(r.interval)
	r.mu.Unlock()
	if d := time.Until(at); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// ---------- ISBN ----------

var nonISBN = regexp.MustCompile(`[^0-9Xx]`)

// NormalizeISBN returns a valid ISBN-13 for any valid ISBN-10/13 input, or "".
func NormalizeISBN(s string) string {
	s = strings.ToUpper(nonISBN.ReplaceAllString(s, ""))
	switch len(s) {
	case 13:
		if validISBN13(s) {
			return s
		}
	case 10:
		if validISBN10(s) {
			return isbn10to13(s)
		}
	}
	return ""
}

// ISBN10 converts a 978-prefixed ISBN-13 to ISBN-10, or "".
func ISBN10(isbn13 string) string {
	isbn13 = NormalizeISBN(isbn13)
	if !strings.HasPrefix(isbn13, "978") {
		return ""
	}
	core := isbn13[3:12]
	sum := 0
	for i, c := range core {
		sum += int(c-'0') * (10 - i)
	}
	check := (11 - sum%11) % 11
	if check == 10 {
		return core + "X"
	}
	return core + strconv.Itoa(check)
}

// LooksLikeISBN reports whether s is (only) an ISBN.
func LooksLikeISBN(s string) bool {
	t := strings.TrimSpace(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "isbn"))
	t = strings.TrimLeft(t, ":= ")
	for _, c := range t {
		if !(unicode.IsDigit(c) || c == '-' || c == ' ' || c == 'x' || c == 'X') {
			return false
		}
	}
	return NormalizeISBN(t) != ""
}

var asinRe = regexp.MustCompile(`^B0[0-9A-Z]{8}$`)

// LooksLikeASIN reports whether s is an Audible/Amazon ASIN (B0xxxxxxxx).
func LooksLikeASIN(s string) bool { return asinRe.MatchString(strings.ToUpper(strings.TrimSpace(s))) }

func validISBN10(s string) bool {
	sum := 0
	for i, c := range s {
		var v int
		switch {
		case c >= '0' && c <= '9':
			v = int(c - '0')
		case c == 'X' && i == 9:
			v = 10
		default:
			return false
		}
		sum += v * (10 - i)
	}
	return sum%11 == 0
}

func validISBN13(s string) bool {
	sum := 0
	for i, c := range s {
		if c < '0' || c > '9' {
			return false
		}
		v := int(c - '0')
		if i%2 == 1 {
			v *= 3
		}
		sum += v
	}
	return sum%10 == 0
}

func isbn10to13(s string) string {
	core := "978" + s[:9]
	sum := 0
	for i, c := range core {
		v := int(c - '0')
		if i%2 == 1 {
			v *= 3
		}
		sum += v
	}
	return core + strconv.Itoa((10-sum%10)%10)
}

// firstISBN picks the first valid ISBN from a list, preferring 13-digit.
func firstISBN(values ...string) string {
	var fallback string
	for _, v := range values {
		n := NormalizeISBN(v)
		if n == "" {
			continue
		}
		if len(nonISBN.ReplaceAllString(v, "")) == 13 {
			return n
		}
		if fallback == "" {
			fallback = n
		}
	}
	return fallback
}

// ---------- text helpers ----------

var (
	tagRe   = regexp.MustCompile(`(?s)<[^>]*>`)
	brRe    = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/li)\s*/?>`)
	spaceRe = regexp.MustCompile(`[ \t]+`)
	nlRe    = regexp.MustCompile(`\n{3,}`)
	yearRe  = regexp.MustCompile(`\b(1[5-9]\d\d|20\d\d)\b`)
)

// cleanText strips HTML and tidies whitespace.
func cleanText(s string) string {
	if s == "" {
		return ""
	}
	s = brRe.ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r", "")
	s = spaceRe.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s = nlRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	return strings.TrimSpace(s)
}

func parseYear(s string) int {
	if m := yearRe.FindString(s); m != "" {
		y, _ := strconv.Atoi(m)
		return y
	}
	return 0
}

// normDate trims an upstream date to YYYY[-MM[-DD]].
func normDate(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	if len(s) == 7 && s[4] == '-' {
		return s
	}
	if y := parseYear(s); y > 0 {
		return strconv.Itoa(y)
	}
	return ""
}

var normRe = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// normKey lowercases and strips punctuation for fuzzy comparison.
func normKey(s string) string {
	s = strings.ToLower(s)
	if i := strings.IndexAny(s, ":("); i > 3 {
		s = s[:i] // drop subtitle / edition notes
	}
	s = normRe.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	for _, p := range []string{"the ", "a ", "an "} {
		s = strings.TrimPrefix(s, p)
	}
	return s
}

func uniqStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		k := strings.ToLower(s)
		if s == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

func authorsAs(names []string, role string) []Person {
	var out []Person
	for _, n := range uniqStrings(names) {
		out = append(out, Person{Name: n, Role: role})
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func httpsURL(u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, "http://") {
		return "https://" + strings.TrimPrefix(u, "http://")
	}
	if strings.HasPrefix(u, "//") {
		return "https:" + u
	}
	return u
}

// searchTerms joins title and author for full-text endpoints.
func searchTerms(q Query) string {
	if t := strings.TrimSpace(q.Text); t != "" {
		return t
	}
	return strings.TrimSpace(strings.TrimSpace(q.Title) + " " + strings.TrimSpace(q.Author))
}
