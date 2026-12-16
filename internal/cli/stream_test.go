package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// syncBuffer is a bytes.Buffer safe to read while a command writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// streamServer serves handle for each connection (zero-based) with an
// event-stream Content-Type and points the CLI at it.
func streamServer(t *testing.T, handle func(w http.ResponseWriter, r *http.Request, conn int)) {
	t.Helper()
	var mu sync.Mutex
	conns := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := conns
		conns++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		handle(w, r, n)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KLAVIYO_API_URL", srv.URL)
	t.Setenv("KLAVIYO_API_KEY", "pk_test")
}

func sendFrames(w http.ResponseWriter, frames string) {
	fmt.Fprint(w, frames)
	w.(http.Flusher).Flush()
}

// runUntil executes cmd with a cancelable context and cancels it, like
// Ctrl-C, once stdout contains want. It returns stdout, stderr, and the
// command's error.
func runUntil(t *testing.T, cmd *cobra.Command, want string, args ...string) (string, string, error) {
	t.Helper()
	saved := opts
	opts = globalOpts{}
	t.Cleanup(func() { opts = saved })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, errOut := &syncBuffer{}, &syncBuffer{}
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	cmd.SetArgs(args)
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()
	for !strings.Contains(out.String(), want) {
		select {
		case err := <-done:
			return out.String(), errOut.String(), err
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %q; stdout:\n%s", want, out.String())
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	return out.String(), errOut.String(), <-done
}

func TestStreamOpPrintsNDJSONAndReconnects(t *testing.T) {
	streamServer(t, func(w http.ResponseWriter, r *http.Request, conn int) {
		if conn == 0 {
			sendFrames(w, "retry: 10\n\ndata: {\"data\": {\"id\": \"1\",\n"+
				"data: \"type\": \"widget\"}}\n\ndata: plain text\n\n")
			return
		}
		if got := r.URL.Query().Get("filter"); got != "x" {
			t.Errorf("filter on reconnect = %q, want x", got)
		}
		sendFrames(w, "data: {\"data\":{\"id\":\"2\"},\"meta\":1}\n\n")
		<-r.Context().Done()
	})
	op := &opSpec{
		Group: "widgets", Name: "watch", Method: "GET", Path: "/api/widgets/watch",
		Query:     []queryParamSpec{{"filter", "filter", "filter", false, nil}},
		Paginated: true,
		Stream:    true,
	}
	cmd := newResourceOpCmd(op)
	if cmd.Flags().Lookup("paginate") != nil {
		t.Error("a stream op must not offer --paginate")
	}

	out, errOut, err := runUntil(t, cmd, `"meta"`, "--filter", "x")
	if err != nil {
		t.Fatalf("Ctrl-C must exit cleanly, got %v", err)
	}
	want := "{\"id\":\"1\",\"type\":\"widget\"}\nplain text\n{\"data\":{\"id\":\"2\"},\"meta\":1}\n"
	if out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
	if !strings.Contains(errOut, "reconnecting") {
		t.Errorf("stderr = %q, want a reconnect notice", errOut)
	}
}

// widgetWatchOp is a stand-in streaming operation, as the generator would
// emit for an endpoint whose spec declares a text/event-stream response.
var widgetWatchOp = opSpec{Group: "widgets", Name: "watch", Method: "GET", Path: "/api/widgets/watch", Stream: true}

// streamRoot is a root command with widgetWatchOp mounted, so global flags
// (--dry-run, --jq) apply as they do to generated commands.
func streamRoot() *cobra.Command {
	root := newRootCmd()
	group := &cobra.Command{Use: "widgets"}
	op := widgetWatchOp
	group.AddCommand(newResourceOpCmd(&op))
	root.AddCommand(group)
	return root
}

// runStreamOp runs `widgets watch` with args and returns combined output.
func runStreamOp(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Cleanup(func() { opts = globalOpts{} })
	root := streamRoot()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(out)
	root.SetArgs(append([]string{"widgets", "watch"}, args...))
	err := root.Execute()
	return out.String(), err
}

func TestStreamOpRendersErrorBody(t *testing.T) {
	t.Setenv("KLAVIYO_API_KEY", "pk_test")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"errors":[{"detail":"missing scope"}]}`)
	}))
	defer srv.Close()
	t.Setenv("KLAVIYO_API_URL", srv.URL)

	out, err := runStreamOp(t, "--no-reconnect")
	if err == nil || err.Error() != "HTTP 403" {
		t.Errorf("err = %v, want HTTP 403", err)
	}
	if !strings.Contains(out, "missing scope") {
		t.Errorf("output = %q, want the API error body", out)
	}
}

func TestStreamDryRunSendsNothing(t *testing.T) {
	count := countingServer(t)
	out, err := runStreamOp(t, "--dry-run")
	if err != nil {
		t.Fatalf("stream --dry-run: %v\n%s", err, out)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}
	if !strings.Contains(out, "text/event-stream") {
		t.Errorf("preview should show the stream Accept header:\n%s", out)
	}
}

func TestStreamJQSkipsUnusableEvents(t *testing.T) {
	streamServer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		sendFrames(w, "data: ping\n\ndata: {\"a\":\"text\"}\n\ndata: {\"a\":{\"b\":1}}\n\n")
		<-r.Context().Done()
	})
	out, errOut, err := runUntil(t, streamRoot(), "1", "widgets", "watch", "--no-reconnect", "--jq", ".a.b")
	if err != nil {
		t.Fatalf("stream ended on a bad event: %v\nstderr: %s", err, errOut)
	}
	if strings.TrimSpace(out) != "1" {
		t.Errorf("stdout = %q, want only the usable event's result", out)
	}
	if strings.Count(errOut, "warning: skipped an event") != 2 {
		t.Errorf("want two skip warnings on stderr, got:\n%s", errOut)
	}
}

func TestStreamPrintsMultiLineTextAsOneLine(t *testing.T) {
	streamServer(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		sendFrames(w, "data: hello\ndata: world\n\ndata: {\"id\":\"1\"}\n\n")
		<-r.Context().Done()
	})
	out, _, err := runUntil(t, streamRoot(), `"id"`, "widgets", "watch", "--no-reconnect")
	if err != nil {
		t.Fatal(err)
	}
	if want := "hello\\nworld\n{\"id\":\"1\"}\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}

func TestStreamEscapesJSONControlsForTerminal(t *testing.T) {
	data := "{\"note\":\"a\u009b31mb\"}"
	for _, toTerminal := range []bool{true, false} {
		var out bytes.Buffer
		if err := printStreamEvent(&out, data, toTerminal); err != nil {
			t.Fatal(err)
		}
		escaped := !strings.ContainsRune(out.String(), 0x9b)
		if escaped != toTerminal {
			t.Errorf("toTerminal=%v: stdout = %q", toTerminal, out.String())
		}
	}
}
