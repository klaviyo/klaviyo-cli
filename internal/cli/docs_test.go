package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const sampleLLMSTxt = `# Klaviyo Developers

## Guides

### Webhooks
- [Working with System Webhooks](https://developers.klaviyo.com/en/docs/working_with_system_webhooks.md): Learn how to receive and verify system webhook requests.
- [Add a Webhook Action to a Flow](https://developers.klaviyo.com/en/docs/how_to_add_a_webhook_action_to_a_flow.md): Learn how to add a webhook action into a Klaviyo flow.

### Other
- [Getting Started](https://developers.klaviyo.com/en/docs/getting_started.md): Start here.
- [Elsewhere](https://example.com/other.md): Not a docs page.
`

// startDocsServer serves the given path-to-response map, answering 404 with a
// Markdown body for anything else (as the real docs site does), and returns
// the paths requested.
func startDocsServer(t *testing.T, pages map[string]string) *[]string {
	t.Helper()
	var mu sync.Mutex
	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.URL.Path)
		mu.Unlock()
		body, ok := pages[r.URL.Path]
		w.Header().Set("Content-Type", "text/markdown")
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "# Page not found")
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	prev := docsBaseURL
	docsBaseURL = srv.URL
	t.Cleanup(func() { docsBaseURL = prev })
	return &requested
}

func TestDocsAPIPrintsPage(t *testing.T) {
	startDocsServer(t, map[string]string{
		"/en/reference/get_profiles.md": "# Get Profiles\nGet all profiles in an account.\n",
	})
	out, err := runCommand(t, "docs", "api", "profiles", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "# Get Profiles") || !strings.Contains(out, "Source: "+docsBaseURL+"/en/reference/get_profiles.md") {
		t.Errorf("output = %q", out)
	}
}

func TestDocsAPIBetaResolvesBetaOps(t *testing.T) {
	op := betaResourceOps[0]
	requested := startDocsServer(t, map[string]string{"/en/reference/" + op.OpID + ".md": "# Beta page\n"})
	if _, err := runCommand(t, "docs", "api", "beta", op.Group, op.Name); err != nil {
		t.Fatal(err)
	}
	if len(*requested) != 1 || (*requested)[0] != "/en/reference/"+op.OpID+".md" {
		t.Errorf("requested = %v", *requested)
	}
}

func TestDocsAPIMissingPageFallsBackToSpec(t *testing.T) {
	startDocsServer(t, nil)
	out, err := runCommand(t, "docs", "api", "campaigns", "schedule-campaign")
	if err != nil {
		t.Fatalf("a missing page should exit 0, got %v", err)
	}
	for _, want := range []string{"# Schedule Campaign", docsBaseURL + "/en/reference/schedule_campaign", "page for schedule_campaign is missing"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestDocsAPIURLMakesNoRequest(t *testing.T) {
	requested := startDocsServer(t, nil)
	out, err := runCommand(t, "docs", "api", "profiles", "list", "--url")
	if err != nil {
		t.Fatal(err)
	}
	if want := docsBaseURL + "/en/reference/get_profiles\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if len(*requested) != 0 {
		t.Errorf("--url made requests: %v", *requested)
	}
}

func TestDocsAPIUnknownCommandHintsSearch(t *testing.T) {
	_, err := runCommand(t, "docs", "api", "profiles", "nope")
	if err == nil || !strings.Contains(err.Error(), "klaviyo search") {
		t.Errorf("err = %v", err)
	}
}

func TestDocsSearchJSON(t *testing.T) {
	startDocsServer(t, map[string]string{"/en/docs/llms.txt": sampleLLMSTxt})
	out, err := runCommand(t, "docs", "search", "WEBHOOK", "flow")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"slug": "how_to_add_a_webhook_action_to_a_flow"`) || strings.Contains(out, "working_with_system_webhooks") {
		t.Errorf("output = %s", out)
	}
}

func TestDocsSearchTable(t *testing.T) {
	startDocsServer(t, map[string]string{"/en/docs/llms.txt": sampleLLMSTxt})
	prev := shouldRenderTable
	shouldRenderTable = func(io.Writer) bool { return true }
	t.Cleanup(func() { shouldRenderTable = prev })
	out, err := runCommand(t, "docs", "search", "webhook")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "working_with_system_webhooks") || !strings.Contains(out, "Learn how to receive and verify system webhook requests.") || strings.Contains(out, "getting_started") {
		t.Errorf("output = %s", out)
	}
}

func TestDocsSlugPrintsPage(t *testing.T) {
	startDocsServer(t, map[string]string{"/en/docs/getting_started.md": "# Getting Started\n"})
	out, err := runCommand(t, "docs", "getting_started")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "# Getting Started") {
		t.Errorf("output = %q", out)
	}
	if _, err := runCommand(t, "docs", "missing_page"); err == nil {
		t.Error("expected an error for a missing guide")
	}
}

func TestDocsStripsBidiControlsOnTerminal(t *testing.T) {
	startDocsServer(t, map[string]string{"/en/docs/spoof.md": "safe\u202eevil\u2066x\u200f\x1b[2K\n"})
	prev := shouldRenderTable
	shouldRenderTable = func(io.Writer) bool { return true }
	t.Cleanup(func() { shouldRenderTable = prev })
	out, err := runCommand(t, "docs", "spoof")
	if err != nil {
		t.Fatal(err)
	}
	if want := `safe\u202eevil\u2066x\u200f\x1b[2K` + "\n"; out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}

func TestSanitizeTerminalBidiControls(t *testing.T) {
	for _, r := range []rune{0x202a, 0x202e, 0x2066, 0x2069, 0x200e, 0x200f, 0x061c} {
		if got := sanitizeTerminal("a" + string(r) + "b"); strings.ContainsRune(got, r) {
			t.Errorf("U+%04X not stripped: %q", r, got)
		}
	}
}

func TestJSONToTerminalEscapesBidiControls(t *testing.T) {
	in := []byte("{\"description\":\"safe\u202eevil\"}\n")
	got := string(escapeBidiJSON(in))
	if strings.ContainsRune(got, 0x202e) || !strings.Contains(got, `\u202e`) {
		t.Errorf("escapeBidiJSON = %q, want U+202E escaped", got)
	}
	var v map[string]string
	if err := json.Unmarshal([]byte(got), &v); err != nil || v["description"] != "safe\u202eevil" {
		t.Errorf("escaped JSON no longer decodes to the same value: %v %q", err, v["description"])
	}
}
