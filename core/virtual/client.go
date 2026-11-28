package virtual

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ProviderTrack represents a normalized track returned by the virtual provider sidecar.
type ProviderTrack struct {
	Provider         string   `json:"provider"`
	ExternalID       string   `json:"external_id"`
	Title            string   `json:"title"`
	Artist           string   `json:"artist"`
	Album            string   `json:"album"`
	Duration         float32  `json:"duration"`
	Format           string   `json:"format"`
	BitRate          int      `json:"bitrate"`
	AvailableFormats []string `json:"available_formats"`
	CoverURL         string   `json:"cover_url"`
	SearchKeyword    string   `json:"search_keyword"`
}

// DownloadedStream describes an audio stream downloaded atomically to disk.
type DownloadedStream struct {
	Format   string
	BitRate  int
	Duration float32
	Size     int64
}

type searchResponse struct {
	Query    string          `json:"query"`
	Provider string          `json:"provider"`
	Tracks   []ProviderTrack `json:"tracks"`
	Error    string          `json:"error,omitempty"`
}

// Client communicates with the external virtual provider sidecar over HTTP.
type Client interface {
	Search(ctx context.Context, query, platform string, page, size int) ([]ProviderTrack, error)
	DownloadStream(ctx context.Context, provider, externalID, keyword, preferredFormat, dstPath string) (*DownloadedStream, error)
	FetchCover(ctx context.Context, provider, externalID, coverURL string) (io.ReadCloser, error)
}

type httpClient struct {
	baseURL       func() string
	authToken     func() string
	searchTimeout func() time.Duration
	streamTimeout func() time.Duration
	httpClient    *http.Client
}

// NewClient constructs a Client whose settings dynamically read from provider functions.
func NewClient(
	baseURL func() string,
	authToken func() string,
	searchTimeout func() time.Duration,
	streamTimeout func() time.Duration,
) Client {
	return &httpClient{
		baseURL:       baseURL,
		authToken:     authToken,
		searchTimeout: searchTimeout,
		streamTimeout: streamTimeout,
		httpClient:    &http.Client{},
	}
}

func (c *httpClient) newRequest(ctx context.Context, method, fullURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, err
	}
	if token := strings.TrimSpace(c.authToken()); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

func (c *httpClient) endpoint(path string, query url.Values) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(c.baseURL()), "/")
	if base == "" {
		return "", errors.New("virtual provider URL is not configured")
	}
	u, err := url.Parse(base + path)
	if err != nil {
		return "", fmt.Errorf("invalid provider URL: %w", err)
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return u.String(), nil
}

func (c *httpClient) Search(ctx context.Context, query, platform string, page, size int) ([]ProviderTrack, error) {
	timeout := c.searchTimeout()
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	q := url.Values{}
	q.Set("q", query)
	if platform != "" {
		q.Set("platform", platform)
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if size > 0 {
		q.Set("size", strconv.Itoa(size))
	}

	fullURL, err := c.endpoint("/v1/search", q)
	if err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, fullURL)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("virtual provider search returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed searchResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decoding virtual search response: %w", err)
	}
	return parsed.Tracks, nil
}

func (c *httpClient) DownloadStream(ctx context.Context, provider, externalID, keyword, preferredFormat, dstPath string) (*DownloadedStream, error) {
	timeout := c.streamTimeout()
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	q := url.Values{}
	q.Set("q", keyword)
	if preferredFormat != "" {
		q.Set("format", preferredFormat)
	}

	path := fmt.Sprintf("/v1/stream/%s/%s", url.PathEscape(provider), url.PathEscape(externalID))
	fullURL, err := c.endpoint(path, q)
	if err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, fullURL)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("virtual provider stream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return nil, fmt.Errorf("creating cache dir: %w", err)
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(dstPath), filepath.Base(dstPath)+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp stream file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmpFile, resp.Body)
	if err != nil {
		return nil, fmt.Errorf("downloading virtual stream: %w", err)
	}
	if written == 0 {
		return nil, errors.New("virtual provider returned empty audio stream")
	}
	if err := tmpFile.Sync(); err != nil {
		return nil, fmt.Errorf("syncing temp stream file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return nil, fmt.Errorf("closing temp stream file: %w", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return nil, fmt.Errorf("committing cached stream file: %w", err)
	}
	cleanupTmp = false

	format := strings.ToLower(strings.TrimSpace(resp.Header.Get("X-Virtual-Format")))
	if format == "" {
		format = strings.ToLower(strings.TrimSpace(preferredFormat))
	}
	if format == "" || format == "best" {
		format = "mp3"
	}
	bitrate, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Virtual-Bitrate")))
	dur64, _ := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("X-Virtual-Duration")), 32)

	return &DownloadedStream{
		Format:   format,
		BitRate:  bitrate,
		Duration: float32(dur64),
		Size:     written,
	}, nil
}

func (c *httpClient) FetchCover(ctx context.Context, provider, externalID, coverURL string) (io.ReadCloser, error) {
	timeout := c.searchTimeout()
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	q := url.Values{}
	q.Set("url", coverURL)
	path := fmt.Sprintf("/v1/cover/%s/%s", url.PathEscape(provider), url.PathEscape(externalID))
	fullURL, err := c.endpoint(path, q)
	if err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, fullURL)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("virtual provider cover returned %d", resp.StatusCode)
	}
	return resp.Body, nil
}
