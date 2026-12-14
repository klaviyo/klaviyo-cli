package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

const (
	// streamHeaderTimeout bounds the wait for response headers only; the
	// body of a stream is open-ended, so there is no total timeout.
	streamHeaderTimeout = 30 * time.Second
	minStreamBackoff    = time.Second
	maxStreamBackoff    = 30 * time.Second
	defaultRecentIDs    = 1024
	maxStreamErrorBody  = 1 << 20
	eventStreamType     = "text/event-stream"
)

// ResumeFunc sees every event and returns the query parameters a reconnect
// should send to continue from it, or nil to leave the current ones. It is
// for endpoints that resume with a cursor in the query instead of the
// standard Last-Event-ID header.
type ResumeFunc func(Event) url.Values

// EventIDFunc returns a stable identity for an event, used to drop repeats
// after a reconnect, or "" when the event has none. It overrides the SSE
// id: field for endpoints that carry the identity in the payload.
type EventIDFunc func(Event) string

// StreamOptions configures Client.Stream.
type StreamOptions struct {
	// Body is sent with every (re)connection.
	Body []byte
	// NoReconnect returns after the first connection ends or fails instead
	// of retrying.
	NoReconnect bool
	// Resume, when set, supplies query parameters for reconnects. It is
	// used only while no event has carried an id:, which resumes through
	// Last-Event-ID instead.
	Resume ResumeFunc
	// EventID, when set, replaces the SSE id: field as the event identity
	// for deduplication.
	EventID EventIDFunc
	// RecentIDs bounds the deduplication window; zero means 1024.
	RecentIDs int
	// OnEvent receives each event in order. Returning an error stops the
	// stream and is returned from Stream.
	OnEvent func(Event) error
	// OnReconnect, when set, is told why a connection ended and how long
	// Stream will wait before opening the next one.
	OnReconnect func(reason string, delay time.Duration)
}

// ResponseError is returned by Stream for a non-2xx response that is not
// retried, carrying the full response so callers can render the API's error
// body like any other command.
type ResponseError struct {
	Response *Response
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("HTTP %d", e.Response.StatusCode)
}

// Stream opens a server-sent event stream and calls opts.OnEvent for each
// event until ctx is canceled, OnEvent fails, or the stream ends for good.
//
// It reconnects when the server closes the stream or the network fails,
// backing off from 1s to a 30s cap with jitter (or waiting the server's
// retry: value). 429 and 5xx responses are retried too, honoring
// Retry-After; any other non-2xx response is returned as a *ResponseError.
// Reconnects send Last-Event-ID when events carried an id:, otherwise the
// parameters from opts.Resume, and events whose ID was already seen are
// dropped. A canceled ctx returns ctx.Err().
func (c *Client) Stream(ctx context.Context, method, path string, query url.Values, opts StreamOptions) error {
	if opts.OnEvent == nil {
		return errors.New("stream: OnEvent is required")
	}
	if opts.RecentIDs <= 0 {
		opts.RecentIDs = defaultRecentIDs
	}
	hc := newStreamHTTPClient()
	defer hc.CloseIdleConnections()
	s := &streamer{
		client: c,
		http:   hc,
		method: method,
		path:   path,
		query:  query,
		opts:   opts,
		seen:   newRecentIDs(opts.RecentIDs),
	}
	return s.run(ctx)
}

// newStreamHTTPClient returns a client with no total timeout, so a stream
// can stay open indefinitely, but a bounded wait for response headers.
// Compression is off so intermediaries cannot buffer events into gzip
// blocks.
func newStreamHTTPClient() *http.Client {
	var t *http.Transport
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		t = dt.Clone()
	} else {
		t = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	t.ResponseHeaderTimeout = streamHeaderTimeout
	t.DisableCompression = true
	return &http.Client{Transport: t}
}

type streamer struct {
	client *Client
	http   *http.Client
	method string
	path   string
	query  url.Values
	opts   StreamOptions

	lastID      string
	resume      url.Values
	serverRetry time.Duration
	reconnected bool
	seen        *recentIDs
}

// attemptResult describes how one connection ended.
type attemptResult struct {
	err        error
	reason     string
	retryable  bool
	retryAfter time.Duration
	delivered  bool
}

func (s *streamer) run(ctx context.Context) error {
	backoff := minStreamBackoff
	for {
		res := s.attempt(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !res.retryable || s.opts.NoReconnect {
			return res.err
		}
		if res.delivered {
			backoff = minStreamBackoff
		}
		var delay time.Duration
		switch {
		case res.retryAfter > 0:
			delay = res.retryAfter
		case s.serverRetry > 0:
			delay = min(s.serverRetry, maxRetryDelay)
		default:
			delay = jitter(backoff)
			backoff = min(backoff*2, maxStreamBackoff)
		}
		s.client.logf("* reconnecting stream in %s (%s)", delay, res.reason)
		if s.opts.OnReconnect != nil {
			s.opts.OnReconnect(res.reason, delay)
		}
		if err := s.client.wait(ctx, delay); err != nil {
			return err
		}
		s.reconnected = true
	}
}

// attempt opens one connection and reads it until it ends.
func (s *streamer) attempt(ctx context.Context) attemptResult {
	req, err := s.client.PrepareRequest(ctx, s.method, s.path, s.requestQuery(), s.opts.Body)
	if err != nil {
		return attemptResult{err: err}
	}
	req.Header.Set("Accept", eventStreamType)
	req.Header.Set("Cache-Control", "no-cache")
	if s.lastID != "" {
		req.Header.Set("Last-Event-ID", s.lastID)
	}
	s.client.logf("> %s %s (revision %s, stream)", s.method, req.URL, s.client.Revision)
	resp, err := s.http.Do(req)
	if err != nil {
		return attemptResult{err: err, reason: err.Error(), retryable: true}
	}
	defer resp.Body.Close()
	summary := &Response{StatusCode: resp.StatusCode, Header: resp.Header}
	s.client.logResponse(summary)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxStreamErrorBody))
		summary.Body = body
		return attemptResult{
			err:        &ResponseError{Response: summary},
			reason:     fmt.Sprintf("HTTP %d", resp.StatusCode),
			retryable:  resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500,
			retryAfter: parseRetryAfter(resp.Header),
		}
	}
	if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != eventStreamType {
		return attemptResult{err: fmt.Errorf("expected Content-Type %s, got %q", eventStreamType, resp.Header.Get("Content-Type"))}
	}
	return s.read(resp.Body)
}

// read consumes events from an open stream body.
func (s *streamer) read(body io.Reader) attemptResult {
	er := NewEventReader(body)
	// Carry the resume ID into the new connection's id buffer too, so a
	// block without id: (a heartbeat) doesn't clear it.
	er.lastID, er.idBuffer = s.lastID, s.lastID
	res := attemptResult{retryable: true}
	for {
		ev, err := er.Next()
		s.lastID = er.LastEventID()
		if d := er.Retry(); d > 0 {
			s.serverRetry = d
		}
		if err != nil {
			switch {
			case errors.Is(err, io.EOF):
				res.reason = "stream closed by server"
			case errors.Is(err, ErrLineTooLong), errors.Is(err, ErrEventTooLarge):
				res.err, res.retryable = err, false
			default:
				res.err, res.reason = err, err.Error()
			}
			return res
		}
		res.delivered = true
		if err := s.handle(ev); err != nil {
			return attemptResult{err: err}
		}
	}
}

// handle runs the resume adapter, drops events already delivered before a
// reconnect, and passes the rest on.
func (s *streamer) handle(ev Event) error {
	if s.opts.Resume != nil {
		if params := s.opts.Resume(ev); params != nil {
			s.resume = params
		}
	}
	id := ev.ID
	if s.opts.EventID != nil {
		id = s.opts.EventID(ev)
	}
	if id != "" {
		repeat := s.reconnected && s.seen.has(id)
		s.seen.add(id)
		if repeat {
			return nil
		}
	}
	return s.opts.OnEvent(ev)
}

// requestQuery is the caller's query plus, when no event has carried an id:
// to resume by header, the resume adapter's parameters.
func (s *streamer) requestQuery() url.Values {
	q := maps.Clone(s.query)
	if q == nil {
		q = url.Values{}
	}
	if s.lastID == "" {
		for k, vs := range s.resume {
			q[k] = slices.Clone(vs)
		}
	}
	return q
}

// jitter returns a random duration in [d/2, d] so many clients reconnecting
// after one outage do not retry in lockstep.
func jitter(d time.Duration) time.Duration {
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

// parseRetryAfter reads a Retry-After header given in seconds, capped like
// the buffered client's.
func parseRetryAfter(h http.Header) time.Duration {
	secs, err := strconv.Atoi(h.Get("Retry-After"))
	if err != nil || secs < 0 {
		return 0
	}
	return min(time.Duration(secs)*time.Second, maxRetryDelay)
}

// recentIDs is a bounded set that forgets its oldest entry when full.
type recentIDs struct {
	ring []string
	next int
	set  map[string]struct{}
}

func newRecentIDs(size int) *recentIDs {
	return &recentIDs{ring: make([]string, size), set: make(map[string]struct{}, size)}
}

func (r *recentIDs) has(id string) bool {
	_, ok := r.set[id]
	return ok
}

func (r *recentIDs) add(id string) {
	if r.has(id) {
		return
	}
	if old := r.ring[r.next]; old != "" {
		delete(r.set, old)
	}
	r.ring[r.next] = id
	r.set[id] = struct{}{}
	r.next = (r.next + 1) % len(r.ring)
}
