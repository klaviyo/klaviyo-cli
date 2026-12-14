package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

// countingServer counts the requests it receives and points the CLI at itself.
func countingServer(t *testing.T) *atomic.Int32 {
	t.Helper()
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KLAVIYO_API_URL", srv.URL)
	t.Setenv("KLAVIYO_API_KEY", "pk_secretvalue")
	return &count
}

func stubStdoutTTY(t *testing.T, tty bool) {
	t.Helper()
	old := stdoutIsTTY
	stdoutIsTTY = func() bool { return tty }
	t.Cleanup(func() { stdoutIsTTY = old })
}

// runCommandWithStdin runs a command with the given text on stdin.
func runCommandWithStdin(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	// Global flags persist in opts after Execute; reset them so a --jq or
	// --dry-run here can't leak into tests that build commands directly.
	t.Cleanup(func() { opts = globalOpts{} })
	root := newRootCmd()
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetErr(out)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

const sendCampaignBody = `{"data":{"type":"campaign-send-job","id":"C1"}}`

func TestDryRunSendsNothingAndRedactsKey(t *testing.T) {
	count := countingServer(t)
	out, err := runCommand(t, "lists", "delete", "abc", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}
	var preview struct {
		Method  string
		URL     string
		Headers map[string]string
		Body    any
	}
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatalf("output is not one JSON object: %v\n%s", err, out)
	}
	if preview.Method != "DELETE" || !strings.HasSuffix(preview.URL, "/api/lists/abc") {
		t.Errorf("preview = %s %s", preview.Method, preview.URL)
	}
	if got := preview.Headers["Authorization"]; got != "Klaviyo-API-Key pk_***********" {
		t.Errorf("Authorization = %q", got)
	}
	if strings.Contains(out, "secretvalue") {
		t.Error("preview leaks the API key")
	}
	if preview.Body != nil {
		t.Errorf("body = %v, want null", preview.Body)
	}
}

func TestDryRunPreviewsJSONBody(t *testing.T) {
	countingServer(t)
	out, err := runCommand(t, "campaigns", "send-campaign", "-d", sendCampaignBody, "--dry-run", "--jq", ".body.data.id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "C1" {
		t.Errorf("output = %q", out)
	}
}

func TestDryRunOnTerminalPrintsHTTPPreview(t *testing.T) {
	countingServer(t)
	stubStdoutTTY(t, true)
	out, err := runCommand(t, "campaigns", "send-campaign", "-d", sendCampaignBody, "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Dry run: nothing was sent.",
		"POST http",
		"/api/campaign-send-jobs",
		"Authorization: Klaviyo-API-Key pk_***********",
		"\n\n{\n  \"data\": {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestDryRunWorksWithoutAPIKey(t *testing.T) {
	seedEmptyConfig(t)
	count := countingServer(t)
	t.Setenv("KLAVIYO_API_KEY", "")

	stderr := captureStderr(t, func() {
		if _, err := runCommand(t, "lists", "delete", "abc", "--dry-run"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(stderr, "no API key found") {
		t.Errorf("stderr = %q, want a missing-key warning", stderr)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}

	if _, err := runCommand(t, "lists", "delete", "abc"); err == nil {
		t.Error("a normal run without a key must still fail")
	}
}

func TestHighRiskNonInteractiveNeedsYes(t *testing.T) {
	count := countingServer(t)
	stubStdinTTY(t, false)

	_, err := runCommand(t, "campaigns", "send-campaign", "-d", sendCampaignBody)
	if err == nil || err.Error() != "campaigns send-campaign is high risk. Pass --yes to run it without a prompt." {
		t.Fatalf("err = %v", err)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}

	if _, err := runCommand(t, "campaigns", "send-campaign", "-d", sendCampaignBody, "--yes"); err != nil {
		t.Fatal(err)
	}
	if got := count.Load(); got != 1 {
		t.Errorf("requests sent = %d, want 1", got)
	}
}

func TestHighRiskWithBodyFromStdinNeedsYes(t *testing.T) {
	count := countingServer(t)
	stubStdinTTY(t, true)

	_, err := runCommandWithStdin(t, sendCampaignBody, "campaigns", "send-campaign", "-d", "-")
	if err == nil || !strings.Contains(err.Error(), "is high risk") {
		t.Fatalf("err = %v", err)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}
}

func TestHighRiskInteractivePrompt(t *testing.T) {
	count := countingServer(t)
	stubStdinTTY(t, true)

	out, err := runCommandWithStdin(t, "y\n", "campaigns", "send-campaign", "-d", sendCampaignBody)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "campaigns send-campaign may be hard to undo.\nContinue? [y/N] ") {
		t.Errorf("prompt = %q", out)
	}
	if got := count.Load(); got != 1 {
		t.Errorf("requests sent after y = %d, want 1", got)
	}

	out, err = runCommandWithStdin(t, "n\n", "campaigns", "send-campaign", "-d", sendCampaignBody)
	if err != ErrAborted {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if !strings.Contains(out, "Aborted.") {
		t.Errorf("output = %q", out)
	}
	if got := count.Load(); got != 1 {
		t.Errorf("requests sent after n = %d, want still 1", got)
	}
}

func TestRawAPICallUsesRiskTier(t *testing.T) {
	count := countingServer(t)
	stubStdinTTY(t, false)

	_, err := runCommand(t, "api", "POST", "/api/campaign-send-jobs", "-d", sendCampaignBody)
	if err == nil || !strings.Contains(err.Error(), "api POST /api/campaign-send-jobs is high risk") {
		t.Fatalf("err = %v", err)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}
}

func TestMediumRiskNonInteractiveRuns(t *testing.T) {
	count := countingServer(t)
	stubStdinTTY(t, false)

	if _, err := runCommand(t, "lists", "delete", "abc"); err != nil {
		t.Fatal(err)
	}
	if got := count.Load(); got != 1 {
		t.Errorf("requests sent = %d, want 1", got)
	}
}

// seedEmptyConfig points the CLI at a config with no accounts.
func seedEmptyConfig(t *testing.T) {
	t.Helper()
	t.Setenv("KLAVIYO_CONFIG_DIR", t.TempDir())
}

// captureStderr returns what fn wrote to the process's stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	fn()
	_ = w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestDryRunRejectedWhereUnsupported(t *testing.T) {
	count := countingServer(t)
	_, err := runCommand(t, "auth", "logout", "acme", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "does not support --dry-run") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if got := count.Load(); got != 0 {
		t.Errorf("requests sent = %d, want 0", got)
	}
}

func TestHelpShowsRiskTier(t *testing.T) {
	for args, want := range map[string]string{
		"campaigns send-campaign": "Risk: high. Prompts for confirmation in a terminal; without one, needs --yes.",
		"lists delete":            "Risk: medium. Prompts for confirmation in a terminal.",
		"lists list":              "",
	} {
		out, err := runCommand(t, append(strings.Fields(args), "--help")...)
		if err != nil {
			t.Fatalf("%s --help: %v", args, err)
		}
		if want == "" {
			if strings.Contains(out, "Risk:") {
				t.Errorf("%s --help shows a risk line for a low-risk command:\n%s", args, out)
			}
			continue
		}
		if !strings.Contains(out, want) {
			t.Errorf("%s --help missing %q", args, want)
		}
	}
}
