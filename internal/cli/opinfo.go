package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/api"
)

// rateLimits is an operation's default rate limit, in the spec's own
// notation (e.g. "10/s", "150/m").
type rateLimits struct {
	Burst  string `json:"burst"`
	Steady string `json:"steady"`
}

var (
	rateLimitsRe    = regexp.MustCompile(`(?m)^Rate limits:\n\s*Burst:\s*(\S+)\s*\n\s*Steady:\s*(\S+)\s*$`)
	scopesRe        = regexp.MustCompile(`(?m)^Scopes:\n((?:[^\n]+\n?)+)`)
	optionalScopeRe = regexp.MustCompile(`(?m)^Optional Scopes:\n((?:[^\n]+\n?)+)`)
)

// parseScopes extracts the required and optional OAuth scopes from an op
// description. Both results are non-nil so they marshal as [] rather than
// null.
func parseScopes(desc string) (scopes, optional []string) {
	return scopeLines(scopesRe, desc), scopeLines(optionalScopeRe, desc)
}

func scopeLines(re *regexp.Regexp, desc string) []string {
	lines := []string{}
	m := re.FindStringSubmatch(desc)
	if m == nil {
		return lines
	}
	for _, line := range strings.Split(m[1], "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// parseRateLimits extracts the default rate limit block from an op
// description, or nil when there is none. Conditional blocks ("Rate limits
// when using ...") are ignored: the pattern needs the colon right after
// "Rate limits", and only the first block is taken.
func parseRateLimits(desc string) *rateLimits {
	m := rateLimitsRe.FindStringSubmatch(desc)
	if m == nil {
		return nil
	}
	return &rateLimits{Burst: m[1], Steady: m[2]}
}

// opCommandPath is the full command, e.g. "campaigns send-campaign" or
// "beta webhooks list".
func opCommandPath(op *opSpec) string {
	path := op.Group + " " + op.Name
	if op.Beta {
		return "beta " + path
	}
	return path
}

// allOps returns every generated operation: stable first, then beta.
func allOps() []*opSpec {
	ops := make([]*opSpec, 0, len(resourceOps)+len(betaResourceOps))
	for _, table := range [][]opSpec{resourceOps, betaResourceOps} {
		for i := range table {
			ops = append(ops, &table[i])
		}
	}
	return ops
}

// printJSON writes v as indented JSON, or through --jq when set, using the
// same output path as API responses.
func printJSON(cmd *cobra.Command, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return printResponse(cmd, &api.Response{StatusCode: 200, Body: buf.Bytes()})
}

// searchResult is one command in `klaviyo search` JSON output: enough to
// pick a command and call it. --help has the flags.
type searchResult struct {
	Command        string      `json:"command"`
	Summary        string      `json:"summary"`
	Method         string      `json:"method"`
	Path           string      `json:"path"`
	Beta           bool        `json:"beta"`
	Scopes         []string    `json:"scopes"`
	OptionalScopes []string    `json:"optional_scopes"`
	RateLimits     *rateLimits `json:"rate_limits"`
	Risk           string      `json:"risk"`
	Docs           string      `json:"docs"`
}

// newSearchResult builds the search JSON entry for op.
func newSearchResult(op *opSpec) searchResult {
	scopes, optional := parseScopes(op.Description)
	docs := fmt.Sprintf(docsURLFmt, api.DefaultRevision, op.OpID)
	if op.Beta {
		docs = fmt.Sprintf(betaDocsURLFmt, op.OpID)
	}
	return searchResult{
		Command:        opCommandPath(op),
		Summary:        op.Summary,
		Method:         op.Method,
		Path:           op.Path,
		Beta:           op.Beta,
		Scopes:         scopes,
		OptionalScopes: optional,
		RateLimits:     parseRateLimits(op.Description),
		Risk:           riskForOp(op).String(),
		Docs:           docs,
	}
}
