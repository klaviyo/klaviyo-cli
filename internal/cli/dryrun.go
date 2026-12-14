package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/api"
)

// dryRunPlaceholderKey stands in for the API key when --dry-run runs with no
// key configured. Its pk_ prefix keeps the redacted preview realistic.
const dryRunPlaceholderKey = "pk_placeholder"

// dryRunAnnotation marks commands that honor --dry-run. The flag is global,
// so without this check a command that never reaches executeRequest (auth,
// config) would silently ignore it and do the real work.
const dryRunAnnotation = "klaviyo.dry-run"

// dryRunSupported is the Annotations value for commands that honor --dry-run.
var dryRunSupported = map[string]string{dryRunAnnotation: "true"}

// rejectUnsupportedDryRun fails a command run with --dry-run unless the
// command honors it.
func rejectUnsupportedDryRun(cmd *cobra.Command, _ []string) error {
	if opts.dryRun && cmd.Annotations[dryRunAnnotation] != "true" {
		return fmt.Errorf("%s does not support --dry-run; nothing was done", commandPath(cmd))
	}
	return nil
}

// dryRunPreview is the machine-readable form of a dry run, printed when
// stdout is not a terminal or --jq is set.
type dryRunPreview struct {
	Method  string            `json:"method"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Body    any               `json:"body"`
}

// printDryRun builds the first request exactly as it would be sent and prints
// it with the API key redacted, without sending anything. Retries and later
// pages of --paginate are not shown.
func printDryRun(cmd *cobra.Command, client *api.Client, req requestSpec) error {
	httpReq, err := client.PrepareRequest(cmd.Context(), req.Method, req.Path, req.Query, req.Body)
	if err != nil {
		return err
	}
	if req.Accept != "" {
		httpReq.Header.Set("Accept", req.Accept)
	}
	headers := redactedHeaders(httpReq.Header)

	tty := stdoutIsTTY()
	if tty {
		fmt.Fprintln(cmd.ErrOrStderr(), "Dry run: nothing was sent.")
	}
	w := cmd.OutOrStdout()
	if tty && opts.jq == "" {
		printDryRunText(w, httpReq, headers, req.Body)
		return nil
	}

	preview := dryRunPreview{Method: httpReq.Method, URL: httpReq.URL.String(), Headers: headers}
	switch {
	case len(req.Body) == 0:
	case json.Valid(req.Body):
		preview.Body = json.RawMessage(req.Body)
	default:
		preview.Body = string(req.Body)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(preview); err != nil {
		return err
	}
	if opts.jq != "" {
		return applyJQ(w, out.Bytes(), opts.jq, tty)
	}
	_, err = w.Write(out.Bytes())
	return err
}

// printDryRunText writes the HTTP-style preview: request line, headers, a
// blank line, then the body (pretty-printed when it is JSON).
func printDryRunText(w io.Writer, req *http.Request, headers map[string]string, body []byte) {
	fmt.Fprintf(w, "%s %s\n", req.Method, req.URL)
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		fmt.Fprintf(w, "%s: %s\n", name, headers[name])
	}
	fmt.Fprintln(w)
	if len(body) == 0 {
		return
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, body, "", "  ") == nil {
		fmt.Fprintln(w, pretty.String())
		return
	}
	// Not JSON and bound for a terminal: neutralize control bytes.
	fmt.Fprintln(w, sanitizeTerminal(string(body)))
}

// redactedHeaders flattens h to one value per header, with the API key masked.
func redactedHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for name, values := range h {
		value := strings.Join(values, ", ")
		if strings.EqualFold(name, "Authorization") {
			value = redactAuthorization(value)
		}
		out[name] = value
	}
	return out
}

// redactAuthorization keeps the auth scheme and the pk_ key prefix and
// replaces the rest of the key with asterisks, e.g.
// "Klaviyo-API-Key pk_abc123" becomes "Klaviyo-API-Key pk_******".
func redactAuthorization(value string) string {
	scheme, key, found := strings.Cut(value, " ")
	if !found {
		return strings.Repeat("*", len(value))
	}
	prefix := ""
	if strings.HasPrefix(key, "pk_") {
		prefix = "pk_"
	}
	return scheme + " " + prefix + strings.Repeat("*", len(key)-len(prefix))
}
