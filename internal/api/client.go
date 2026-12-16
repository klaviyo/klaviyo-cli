// Package api provides a minimal HTTP client for the Klaviyo API.
//
// It handles authentication headers, the API revision header, and retries
// for rate-limited (429) and transient server errors.
package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultRevision (see revision_gen.go) is generated from the vendored
// OpenAPI spec; override per request with --revision.
const (
	defaultBaseURL = "https://a.klaviyo.com"
	maxAttempts    = 4
	// maxRetryDelay caps Retry-After so a hostile or broken proxy cannot
	// hang the CLI with an arbitrarily large value.
	maxRetryDelay = 60 * time.Second
)

// baseURL honors KLAVIYO_API_URL, a development/testing override (used by
// tests to point at a local server). Unset in normal use.
func baseURL() string {
	if u := os.Getenv("KLAVIYO_API_URL"); u != "" {
		return u
	}
	return defaultBaseURL
}

// Client is an authenticated Klaviyo API client bound to one account's key.
type Client struct {
	BaseURL  string
	Revision string
	// Verbose, when non-nil, receives one line per request attempt and per
	// response (status, headers, retry decisions) — typically stderr.
	Verbose io.Writer

	apiKey    string
	userAgent string
	http      *http.Client
	// sleep is stubbed in tests to avoid real backoff waits; when nil,
	// wait() uses a context-aware timer.
	sleep func(time.Duration)
}

// NewClient returns a client using the given private API key and revision.
// cliVersion is embedded in the User-Agent header.
func NewClient(apiKey, revision, cliVersion string) *Client {
	if revision == "" {
		revision = DefaultRevision
	}
	return &Client{
		BaseURL:   baseURL(),
		Revision:  revision,
		apiKey:    apiKey,
		userAgent: "klaviyo-cli/" + cliVersion,
		http:      &http.Client{Timeout: 60 * time.Second},
	}
}

// Response is a completed API response with its body fully read.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// OK reports whether the response status is in the 2xx range.
func (r *Response) OK() bool { return r.StatusCode >= 200 && r.StatusCode < 300 }

// Do performs an API request and returns the response.
//
// path may be given with or without a leading slash (e.g. "api/profiles").
// 429 responses are retried honoring Retry-After; 5xx responses are retried
// only for idempotent methods (GET/HEAD). A non-2xx final response is
// returned without error so callers can render the API's error body.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body []byte) (*Response, error) {
	var resp *Response
	for attempt := 1; ; attempt++ {
		req, err := c.PrepareRequest(ctx, method, path, query, body)
		if err != nil {
			return nil, err
		}
		c.logf("> %s %s (revision %s, attempt %d/%d)", method, req.URL, c.Revision, attempt, maxAttempts)
		resp, err = c.doOnce(req)
		if err != nil {
			return nil, err
		}
		c.logResponse(resp)
		if attempt >= maxAttempts || !c.shouldRetry(method, resp.StatusCode) {
			return resp, nil
		}
		delay := retryDelay(resp, attempt)
		c.logf("* retrying HTTP %d in %s", resp.StatusCode, delay)
		if err := c.wait(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// logf writes one verbose line when Verbose is set.
func (c *Client) logf(format string, args ...any) {
	if c.Verbose == nil {
		return
	}
	fmt.Fprintf(c.Verbose, format+"\n", args...)
}

// logResponse writes the response status and headers. Header values are
// server-supplied text possibly bound for a terminal, so control characters
// are neutralized.
func (c *Client) logResponse(resp *Response) {
	if c.Verbose == nil {
		return
	}
	c.logf("< HTTP %d", resp.StatusCode)
	keys := make([]string, 0, len(resp.Header))
	for k := range resp.Header {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range resp.Header[k] {
			c.logf("<   %s: %s", k, scrubControl(v))
		}
	}
}

// scrubControl replaces control characters so hostile header values cannot
// inject terminal escape sequences into verbose output.
func scrubControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '.'
		}
		return r
	}, s)
}

// wait sleeps for d or until ctx is canceled, whichever comes first.
func (c *Client) wait(ctx context.Context, d time.Duration) error {
	if c.sleep != nil {
		c.sleep(d)
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) buildURL(path string, query url.Values) (string, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u, err := url.Parse(c.BaseURL + path)
	if err != nil {
		return "", fmt.Errorf("invalid path %q: %w", path, err)
	}
	if len(query) > 0 {
		q := u.Query()
		for k, vs := range query {
			for _, v := range vs {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

// PrepareRequest builds the exact HTTP request Do sends for one attempt:
// URL, query, and the auth, revision, Accept, Content-Type (only with a
// body), and User-Agent headers. It sends nothing, so callers can inspect
// the request or reuse its headers.
func (c *Client) PrepareRequest(ctx context.Context, method, path string, query url.Values, body []byte) (*http.Request, error) {
	u, err := c.buildURL(path, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Klaviyo-API-Key "+c.apiKey)
	req.Header.Set("revision", c.Revision)
	req.Header.Set("Accept", "application/vnd.api+json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/vnd.api+json")
	}
	return req, nil
}

func (c *Client) doOnce(req *http.Request) (*Response, error) {
	httpResp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(httpResp.Body); err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}
	return &Response{
		StatusCode: httpResp.StatusCode,
		Header:     httpResp.Header,
		Body:       buf.Bytes(),
	}, nil
}

func (c *Client) shouldRetry(method string, status int) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status >= 500 && (method == http.MethodGet || method == http.MethodHead) {
		return true
	}
	return false
}

func retryDelay(resp *Response, attempt int) time.Duration {
	if s := resp.Header.Get("Retry-After"); s != "" {
		if secs, err := strconv.Atoi(s); err == nil && secs >= 0 {
			return min(time.Duration(secs)*time.Second, maxRetryDelay)
		}
	}
	// Exponential backoff: 1s, 2s, 4s.
	return time.Duration(1<<(attempt-1)) * time.Second
}
