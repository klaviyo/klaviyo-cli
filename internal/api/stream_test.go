package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"
)

// sseServer calls handle with a zero-based connection number for each
// request, after setting the event-stream Content-Type.
func sseServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, conn int)) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	conn := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := conn
		conn++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		handle(w, r, n)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func send(w http.ResponseWriter, frames string) {
	fmt.Fprint(w, frames)
	w.(http.Flusher).Flush()
}

// collect runs Stream and cancels it once want events arrived, returning
// their data.
func collect(t *testing.T, c *Client, opts StreamOptions, want int) ([]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got []string
	opts.OnEvent = func(ev Event) error {
		got = append(got, ev.Data)
		if len(got) == want {
			cancel()
		}
		return nil
	}
	err := c.Stream(ctx, "GET", "/api/things", url.Values{"filter": {"x"}}, opts)
	return got, err
}

func TestStreamReconnectResumesWithLastEventID(t *testing.T) {
	var resumeHeader string
	srv := sseServer(t, func(w http.ResponseWriter, r *http.Request, conn int) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
		if conn == 0 {
			send(w, "id: 1\ndata: a\n\nid: 2\ndata: b\n\n")
			return
		}
		resumeHeader = r.Header.Get("Last-Event-ID")
		// A server may replay the last event on resume.
		send(w, "id: 2\ndata: b\n\nid: 3\ndata: c\n\n")
		<-r.Context().Done()
	})

	got, err := collect(t, newTestClient(srv.URL), StreamOptions{}, 3)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context canceled", err)
	}
	if resumeHeader != "2" {
		t.Errorf("Last-Event-ID = %q, want 2", resumeHeader)
	}
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v (no repeat of b)", got, want)
	}
}

func TestStreamReconnectResumesThroughAdapter(t *testing.T) {
	var resumeQuery url.Values
	var resumeHeader string
	srv := sseServer(t, func(w http.ResponseWriter, r *http.Request, conn int) {
		if conn == 0 {
			send(w, "event: log\ndata: x1\n\nevent: log\ndata: x2\n\nevent: checkpoint\ndata: 42\n\n")
			return
		}
		resumeQuery, resumeHeader = r.URL.Query(), r.Header.Get("Last-Event-ID")
		send(w, "event: log\ndata: x2\n\nevent: log\ndata: x3\n\n")
		<-r.Context().Done()
	})
	opts := StreamOptions{
		Resume: func(ev Event) url.Values {
			if ev.Type == "checkpoint" {
				return url.Values{"cursor": {ev.Data}}
			}
			return nil
		},
		EventID: func(ev Event) string {
			if ev.Type == "log" {
				return ev.Data
			}
			return ""
		},
	}

	got, _ := collect(t, newTestClient(srv.URL), opts, 4)
	if resumeQuery.Get("cursor") != "42" || resumeQuery.Get("filter") != "x" {
		t.Errorf("reconnect query = %v, want cursor=42 and the original filter", resumeQuery)
	}
	if resumeHeader != "" {
		t.Errorf("Last-Event-ID = %q, want none without id: lines", resumeHeader)
	}
	if want := []string{"x1", "x2", "42", "x3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v (no repeat of x2)", got, want)
	}
}

func TestStreamNonSuccessReturnsResponseError(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"errors":[{"detail":"missing scope"}]}`)
	}))
	defer srv.Close()

	err := newTestClient(srv.URL).Stream(context.Background(), "GET", "/api/things", nil, StreamOptions{
		OnEvent: func(Event) error { return nil },
	})
	var respErr *ResponseError
	if !errors.As(err, &respErr) {
		t.Fatalf("err = %v, want *ResponseError", err)
	}
	if respErr.Response.StatusCode != 403 || string(respErr.Response.Body) != `{"errors":[{"detail":"missing scope"}]}` {
		t.Errorf("response = %d %s", respErr.Response.StatusCode, respErr.Response.Body)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1 (403 is not retried)", requests)
	}
}

func TestStreamRetriesRateLimitHonoringRetryAfter(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send(w, "data: hello\n\n")
	}))
	defer srv.Close()
	c := newTestClient(srv.URL)
	var delays []time.Duration
	c.sleep = func(d time.Duration) { delays = append(delays, d) }

	got, err := collect(t, c, StreamOptions{}, 1)
	if !errors.Is(err, context.Canceled) || len(got) != 1 {
		t.Fatalf("got %v, err %v", got, err)
	}
	if !reflect.DeepEqual(delays, []time.Duration{7 * time.Second}) {
		t.Errorf("delays = %v, want [7s] from Retry-After", delays)
	}
}

func TestStreamRejectsWrongContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	err := newTestClient(srv.URL).Stream(context.Background(), "GET", "/api/things", nil, StreamOptions{
		OnEvent: func(Event) error { return nil },
	})
	if err == nil {
		t.Fatal("want a content-type error")
	}
}

func TestStreamNoReconnectReturnsWhenServerCloses(t *testing.T) {
	srv := sseServer(t, func(w http.ResponseWriter, _ *http.Request, conn int) {
		if conn > 0 {
			t.Error("reconnected despite NoReconnect")
		}
		send(w, "data: only\n\n")
	})
	var got []string
	err := newTestClient(srv.URL).Stream(context.Background(), "GET", "/api/things", nil, StreamOptions{
		NoReconnect: true,
		OnEvent:     func(ev Event) error { got = append(got, ev.Data); return nil },
	})
	if err != nil || !reflect.DeepEqual(got, []string{"only"}) {
		t.Errorf("got %v, err %v", got, err)
	}
}

func TestStreamContextCancelStopsPromptly(t *testing.T) {
	srv := sseServer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		send(w, "data: first\n\n")
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- newTestClient(srv.URL).Stream(ctx, "GET", "/api/things", nil, StreamOptions{
			OnEvent: func(Event) error { cancel(); return nil },
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Stream did not return after cancel")
	}
}

func TestStreamKeepsResumeIDAcrossHeartbeatOnlyConnection(t *testing.T) {
	var resumeHeaders []string
	var mu sync.Mutex
	srv := sseServer(t, func(w http.ResponseWriter, r *http.Request, conn int) {
		mu.Lock()
		resumeHeaders = append(resumeHeaders, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		switch conn {
		case 0:
			send(w, "id: 7\nretry: 10\ndata: a\n\n")
		case 1:
			send(w, ": ping\n\n")
		default:
			send(w, "id: 8\ndata: b\n\n")
			<-r.Context().Done()
		}
	})

	if _, err := collect(t, newTestClient(srv.URL), StreamOptions{}, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"", "7", "7"}; !reflect.DeepEqual(resumeHeaders[:3], want) {
		t.Errorf("Last-Event-ID per connection = %q, want %q", resumeHeaders[:3], want)
	}
}
