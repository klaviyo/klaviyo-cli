package cli

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestSearchRanksWebhooksListFirst(t *testing.T) {
	out, err := runCommand(t, "search", "webhook")
	if err != nil {
		t.Fatal(err)
	}
	var results []searchResult
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("non-TTY output is not a JSON array: %v\n%s", err, out)
	}
	if len(results) == 0 || len(results) > defaultSearchLimit {
		t.Fatalf("got %d results, want 1 to %d", len(results), defaultSearchLimit)
	}
	if results[0].Command != "webhooks list" {
		t.Errorf("first result = %q, want %q", results[0].Command, "webhooks list")
	}
}

func TestSearchExactNameAndGroupRankFirst(t *testing.T) {
	ops := rankOps("campaigns send-campaign")
	if got := opCommandPath(ops[0]); got != "campaigns send-campaign" {
		t.Errorf("first = %q, want campaigns send-campaign", got)
	}
}

func TestSearchIncludesBetaMarked(t *testing.T) {
	betaOp := betaResourceOps[0]
	query := betaOp.Group + " " + betaOp.Name
	restore := shouldRenderTable
	shouldRenderTable = func(io.Writer) bool { return true }
	t.Cleanup(func() { shouldRenderTable = restore })

	out, err := runCommand(t, "search", query, "--limit", "0")
	if err != nil {
		t.Fatal(err)
	}
	want := "beta " + betaOp.Group + " " + betaOp.Name + " [BETA]"
	if !strings.Contains(out, want) {
		t.Errorf("table missing %q:\n%s", want, out)
	}
	if !strings.HasPrefix(out, "COMMAND") {
		t.Errorf("table header missing:\n%s", out)
	}
}

func TestSearchLimitHint(t *testing.T) {
	restore := shouldRenderTable
	shouldRenderTable = func(io.Writer) bool { return true }
	t.Cleanup(func() { shouldRenderTable = restore })

	out, err := runCommand(t, "search", "webhook", "--limit", "3")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, " more. Use --limit 0 for all.") {
		t.Errorf("missing trailing hint:\n%s", out)
	}
}

func TestSearchNoMatchFails(t *testing.T) {
	out, err := runCommand(t, "search", "zzzqqxx")
	if err == nil || !strings.Contains(err.Error(), "no commands match") {
		t.Errorf("err = %v, out = %q; want no-match error", err, out)
	}
}

func TestSearchJQ(t *testing.T) {
	out, err := runCommand(t, "search", "webhook", "--jq", ".[0].command")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "webhooks list" {
		t.Errorf("out = %q", out)
	}
}

func TestSearchJSONIsNotTruncatedByDefault(t *testing.T) {
	out, err := runCommand(t, "search", "list", "--jq", "length")
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || n <= defaultSearchLimit {
		t.Errorf("JSON search returned %q results; want every match, more than the table's default %d", out, defaultSearchLimit)
	}
}
