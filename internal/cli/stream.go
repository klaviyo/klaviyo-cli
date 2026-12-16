package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/api"
)

// streamRequest is one fully resolved request for a streaming operation.
type streamRequest struct {
	Op          *opSpec
	Method      string
	Path        string
	Query       url.Values
	Body        []byte
	NoReconnect bool
}

// addStreamFlags registers the flags every streaming command shares.
func addStreamFlags(cmd *cobra.Command, noReconnect *bool) {
	cmd.Flags().BoolVar(noReconnect, "no-reconnect", false, "exit when the stream ends or the connection drops instead of reconnecting")
}

// runStream sends a streaming request and prints each event's data as one
// line (NDJSON) until the server ends the stream for good or the user
// presses Ctrl-C, which exits cleanly. Reconnect notices go to stderr.
func runStream(cmd *cobra.Command, client *api.Client, req streamRequest) error {
	if opts.jq != "" {
		if _, err := gojq.Parse(opts.jq); err != nil {
			return fmt.Errorf("invalid --jq expression: %w", err)
		}
	}
	spec := requestSpec{Op: req.Op, Method: req.Method, Path: req.Path, Query: req.Query, Body: req.Body, Accept: "text/event-stream"}
	if opts.dryRun {
		return printDryRun(cmd, client, spec)
	}
	if err := confirmRisk(cmd, spec); err != nil {
		return err
	}
	// os.Interrupt is the portable signal: on Windows it carries Ctrl-C.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
	defer stop()

	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	toTerminal := shouldRenderTable(out)
	err := client.Stream(ctx, req.Method, req.Path, req.Query, api.StreamOptions{
		Body:        req.Body,
		NoReconnect: req.NoReconnect,
		OnEvent: func(ev api.Event) error {
			err := printStreamEvent(out, ev.Data, toTerminal)
			var skip *skippedEventError
			if errors.As(err, &skip) {
				// One unusable event (a keepalive, or a jq error on an odd
				// payload) shouldn't end a long-lived stream.
				fmt.Fprintf(errOut, "warning: skipped an event: %s\n", sanitizeTerminal(skip.Error()))
				return nil
			}
			return err
		},
		OnReconnect: func(reason string, delay time.Duration) {
			fmt.Fprintf(errOut, "stream interrupted (%s); reconnecting in %s\n", sanitizeTerminal(reason), delay.Round(100*time.Millisecond))
		},
	})
	var respErr *api.ResponseError
	switch {
	case errors.As(err, &respErr):
		return printResponse(cmd, respErr.Response)
	case errors.Is(err, context.Canceled):
		return nil
	}
	return err
}

// printStreamEvent writes one event's data as a single line. JSON is
// compacted, and a JSON:API document whose only member is a "data" object is
// unwrapped to that object. --jq filters what would be printed. Anything
// that is not JSON is printed as-is. Terminal output escapes control characters.
func printStreamEvent(w io.Writer, data string, toTerminal bool) error {
	if strings.TrimSpace(data) == "" {
		return nil
	}
	payload, ok := compactEventJSON([]byte(data))
	if opts.jq != "" {
		if !ok {
			return &skippedEventError{errors.New("--jq needs JSON event data")}
		}
		// Filter into a buffer so a jq error on this event is told apart
		// from a failed write, which must still end the stream.
		var buf bytes.Buffer
		if err := applyJQ(&buf, payload, opts.jq, toTerminal); err != nil {
			return &skippedEventError{err}
		}
		_, err := w.Write(buf.Bytes())
		return err
	}
	if !ok {
		// One event is one output line: multi-line text keeps its line
		// breaks as \n escapes.
		data = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(data)
		if toTerminal {
			data = sanitizeTerminal(data)
		}
		_, err := fmt.Fprintln(w, data)
		return err
	}
	if toTerminal {
		payload = escapeTerminalJSON(payload)
	}
	_, err := fmt.Fprintf(w, "%s\n", payload)
	return err
}

// skippedEventError marks an event that couldn't be printed, as opposed to a
// failure of the stream or its output.
type skippedEventError struct{ err error }

func (e *skippedEventError) Error() string { return e.err.Error() }

// compactEventJSON returns data as compact single-line JSON, unwrapping a
// lone top-level "data" object, and false when data is not JSON.
func compactEventJSON(data []byte) ([]byte, bool) {
	data = bytes.TrimSpace(data)
	if !json.Valid(data) {
		return nil, false
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) == nil && len(doc) == 1 {
		if inner := bytes.TrimSpace(doc["data"]); bytes.HasPrefix(inner, []byte("{")) {
			data = inner
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}
