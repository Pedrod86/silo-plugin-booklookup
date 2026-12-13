package lookup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Silo talks to the Silo server's own API with an admin's API key, to find
// books in the library and apply a lookup result to one of them. The plugin
// page's browser credential only reaches plugin routes, so this goes
// server-side.
type Silo struct {
	// BaseURL is the Silo server as this plugin reaches it, e.g. http://127.0.0.1:8080.
	BaseURL string
	// APIKey is an API key (sa_…) owned by an admin account.
	APIKey string
	// HTTP is the client to use; nil means a client with a 30-second timeout.
	HTTP *http.Client
}

// ErrNotConfigured means the admin hasn't set the API key yet.
var ErrNotConfigured = errors.New("set a Silo API key in the plugin's settings to grab metadata into your library")

// Configured reports whether the plugin can call Silo.
func (s *Silo) Configured() bool { return s != nil && strings.TrimSpace(s.APIKey) != "" }

func (s *Silo) base() string {
	b := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	if b == "" {
		b = "http://127.0.0.1:8080"
	}
	if !strings.Contains(b, "://") {
		b = "http://" + b
	}
	return b
}

func (s *Silo) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// LibraryBook is one book in the Silo library.
type LibraryBook struct {
	ContentID string   `json:"content_id"`
	Title     string   `json:"title"`
	Authors   []string `json:"authors,omitempty"`
	Year      int      `json:"year,omitempty"`
	Type      string   `json:"type"`
	PosterURL string   `json:"poster_url,omitempty"`
	Status    string   `json:"status,omitempty"`
}

type apiError struct {
	Status int
	Msg    string
}

func (e *apiError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("Silo answered %d: %s", e.Status, e.Msg)
	}
	return fmt.Sprintf("Silo answered %d", e.Status)
}

func (s *Silo) do(ctx context.Context, method, path string, query url.Values, profileID string, body any, out any) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	u := s.base() + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(s.APIKey))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if profileID != "" {
		req.Header.Set("X-Profile-Id", profileID)
	}
	res, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach Silo at %s: %w", s.base(), err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode >= 300 {
		return problemError(res.StatusCode, data)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// SearchLibrary finds books and audiobooks in the library whose title or
// author matches q. kind is "ebook", "audiobook" or "" for both.
func (s *Silo) SearchLibrary(ctx context.Context, q, kind, profileID string) ([]LibraryBook, error) {
	kinds := []string{"ebook", "audiobook"}
	if kind == "ebook" || kind == "audiobook" {
		kinds = []string{kind}
	}
	out := []LibraryBook{}
	var firstErr error
	for _, k := range kinds {
		v := url.Values{}
		v.Set("q", q)
		v.Set("type", k)
		v.Set("limit", "24")
		v.Set("skip_total", "true")
		v.Set("image_size", "small")
		var page struct {
			Items []struct {
				ContentID string   `json:"content_id"`
				Title     string   `json:"title"`
				Authors   []string `json:"authors"`
				Year      int      `json:"year"`
				Type      string   `json:"type"`
				PosterURL string   `json:"poster_url"`
				Status    string   `json:"status"`
			} `json:"items"`
		}
		err := s.do(ctx, http.MethodGet, "/api/v2/catalog", v, profileID, nil, &page)
		// The key's account may not own the viewer's profile; try as the account.
		var ae *apiError
		if err != nil && profileID != "" && errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnprocessableEntity) {
			err = s.do(ctx, http.MethodGet, "/api/v2/catalog", v, "", nil, &page)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, it := range page.Items {
			if it.ContentID == "" {
				continue
			}
			t := it.Type
			if t == "" {
				t = k
			}
			out = append(out, LibraryBook{ContentID: it.ContentID, Title: it.Title, Authors: it.Authors, Year: it.Year, Type: t, PosterURL: it.PosterURL, Status: it.Status})
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// ApplyMatch identifies contentID with these provider IDs. Silo then asks
// its metadata providers (this plugin among them) for the book's details,
// cover included, and saves them.
func (s *Silo) ApplyMatch(ctx context.Context, contentID string, providerIDs map[string]string) (string, bool, error) {
	var res struct {
		ContentID string `json:"content_id"`
		Updated   bool   `json:"updated"`
	}
	err := s.do(ctx, http.MethodPost, "/api/v2/admin/items/"+url.PathEscape(contentID)+"/match/apply", nil, "",
		map[string]any{"provider_ids": providerIDs}, &res)
	return res.ContentID, res.Updated, err
}

// MetadataEdit is the subset of Silo's item metadata edit that a book
// lookup result fills. Nil members are left as they are.
type MetadataEdit struct {
	Title       *string   `json:"title,omitempty"`
	SortTitle   *string   `json:"sort_title,omitempty"`
	Overview    *string   `json:"overview,omitempty"`
	Tagline     *string   `json:"tagline,omitempty"`
	Year        *int      `json:"year,omitempty"`
	Runtime     *int      `json:"runtime,omitempty"`
	Genres      *[]string `json:"genres,omitempty"`
	Studios     *[]string `json:"studios,omitempty"`
	ReleaseDate *string   `json:"release_date,omitempty"`
	Status      *string   `json:"status,omitempty"`
}

// UpdateMetadata writes fields straight onto the item, so the result the
// admin picked is what the book shows even when another provider in the
// library's chain would win a match.
func (s *Silo) UpdateMetadata(ctx context.Context, contentID string, edit MetadataEdit) error {
	return s.do(ctx, http.MethodPatch, "/api/v2/admin/items/"+url.PathEscape(contentID)+"/metadata", nil, "", edit, nil)
}

// maxCoverBytes is Silo's upload limit for artwork.
const maxCoverBytes = 10 << 20

// DownloadCover fetches a cover image from a book source.
func (s *Silo) DownloadCover(ctx context.Context, coverURL string) ([]byte, error) {
	if !strings.HasPrefix(strings.ToLower(coverURL), "https://") {
		return nil, errors.New("cover is not an https URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "silo-plugin-booklookup")
	res, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cover download answered %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxCoverBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCoverBytes {
		return nil, errors.New("cover is larger than 10 MB")
	}
	switch ct := http.DetectContentType(data); ct {
	case "image/jpeg", "image/png", "image/webp":
	default:
		return nil, fmt.Errorf("cover is %s, not a JPEG, PNG or WebP image", ct)
	}
	// Open Library answers a 1x1 GIF/43-byte placeholder for missing covers;
	// anything this small is not a real cover.
	if len(data) < 1024 {
		return nil, errors.New("source has no real cover image")
	}
	return data, nil
}

// UploadPoster stores image as the item's poster (a book's cover).
func (s *Silo) UploadPoster(ctx context.Context, contentID string, image []byte) error {
	if !s.Configured() {
		return ErrNotConfigured
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("type", "poster"); err != nil {
		return err
	}
	part, err := mw.CreateFormFile("image", "cover"+imageExt(image))
	if err != nil {
		return err
	}
	if _, err := part.Write(image); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		s.base()+"/api/v2/admin/items/"+url.PathEscape(contentID)+"/images/upload", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(s.APIKey))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("couldn't reach Silo at %s: %w", s.base(), err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return problemError(res.StatusCode, data)
	}
	return nil
}

func imageExt(b []byte) string {
	switch http.DetectContentType(b) {
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	}
	return ".jpg"
}

// problemError reads Silo's problem+json error body.
func problemError(status int, data []byte) error {
	var p struct {
		Detail  string `json:"detail"`
		Title   string `json:"title"`
		Message string `json:"message"`
		Error   any    `json:"error"`
	}
	_ = json.Unmarshal(data, &p)
	msg := p.Detail
	if msg == "" {
		msg = p.Message
	}
	if msg == "" {
		msg = p.Title
	}
	if msg == "" {
		if e, ok := p.Error.(string); ok {
			msg = e
		}
	}
	return &apiError{Status: status, Msg: msg}
}
