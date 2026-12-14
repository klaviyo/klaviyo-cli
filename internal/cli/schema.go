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

// flagSchema describes one command flag. Query parameters are typed
// "string" because the op tables carry no query parameter types.
type flagSchema struct {
	Name        string   `json:"name"`
	Short       string   `json:"short,omitempty"`
	Type        string   `json:"type"`
	Required    bool     `json:"required"`
	Description string   `json:"description"`
	Enum        []string `json:"enum,omitempty"`
}

// opSchema is the machine-readable contract of one command, emitted by
// `klaviyo schema` and `klaviyo search --json`. Agents depend on these
// field names; treat them as frozen.
type opSchema struct {
	Command           string       `json:"command"`
	OpID              string       `json:"op_id"`
	Summary           string       `json:"summary"`
	Method            string       `json:"method"`
	Path              string       `json:"path"`
	Revision          string       `json:"revision"`
	Beta              bool         `json:"beta"`
	Scopes            []string     `json:"scopes"`
	OptionalScopes    []string     `json:"optional_scopes"`
	RateLimits        *rateLimits  `json:"rate_limits"`
	Risk              string       `json:"risk"`
	PathParams        []string     `json:"path_params"`
	Flags             []flagSchema `json:"flags"`
	BodyFlagsComplete *bool        `json:"body_flags_complete"`
	Docs              string       `json:"docs"`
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

// schemaFlags lists the flags newResourceOpCmd registers for op, in
// registration order. Global flags are not included.
func schemaFlags(op *opSpec) []flagSchema {
	flags := []flagSchema{}
	for _, q := range op.Query {
		flags = append(flags, flagSchema{Name: q.Flag, Type: "string", Required: q.Required, Description: q.Help, Enum: q.Enum})
	}
	if op.HasBody {
		flags = append(flags, flagSchema{
			Name:        "data",
			Short:       "d",
			Type:        "string",
			Required:    len(op.Body) == 0,
			Description: dataFlagHelp,
		})
		for _, f := range op.Body {
			flags = append(flags, flagSchema{Name: f.Flag, Type: f.Type, Required: bodyFieldRequired(f), Description: f.Help})
		}
	}
	if op.Paginated {
		flags = append(flags, flagSchema{Name: "paginate", Type: "boolean", Description: "follow cursor pagination and merge all pages"})
	}
	return flags
}

// newOpSchema builds the schema contract for one operation.
func newOpSchema(op *opSpec) opSchema {
	scopes, optional := parseScopes(op.Description)
	revision, docs := api.DefaultRevision, fmt.Sprintf(docsURLFmt, api.DefaultRevision, op.OpID)
	if op.Beta {
		revision, docs = api.DefaultBetaRevision, fmt.Sprintf(betaDocsURLFmt, op.OpID)
	}
	pathParams := op.PathParams
	if pathParams == nil {
		pathParams = []string{}
	}
	return opSchema{
		Command:           opCommandPath(op),
		OpID:              op.OpID,
		Summary:           op.Summary,
		Method:            op.Method,
		Path:              op.Path,
		Revision:          revision,
		Beta:              op.Beta,
		Scopes:            scopes,
		OptionalScopes:    optional,
		RateLimits:        parseRateLimits(op.Description),
		Risk:              riskForOp(op).String(),
		PathParams:        pathParams,
		Flags:             schemaFlags(op),
		BodyFlagsComplete: bodyFlagsComplete(op),
		Docs:              docs,
	}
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

// findOp looks up an operation by group and name in the stable or beta table.
func findOp(beta bool, group, name string) *opSpec {
	for _, op := range allOps() {
		if op.Beta == beta && op.Group == group && op.Name == name {
			return op
		}
	}
	return nil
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

func newSchemaCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "schema <group> <command> | beta <group> <command> | --all",
		Short: "Describe a command as JSON (flags, scopes, rate limits, risk)",
		Long: `Print the machine-readable contract of a command: its HTTP method and path,
flags, OAuth scopes, rate limits, risk tier, and docs link. Built for scripts
and agents that need to construct a call without parsing help text.

body_flags_complete is false when the command takes a request body but has
no body attribute flags, so the body must be passed as raw JSON with --data;
see the docs link for the body shape.`,
		Example: `  klaviyo schema campaigns send-campaign
  klaviyo schema beta webhooks list
  klaviyo schema --all --jq '.[] | select(.risk == "high") | .command'`,
		Args: cobra.MaximumNArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if all {
				if len(args) > 0 {
					return fmt.Errorf("--all takes no arguments")
				}
				ops := allOps()
				schemas := make([]opSchema, len(ops))
				for i, op := range ops {
					schemas[i] = newOpSchema(op)
				}
				return printJSON(cmd, schemas)
			}
			beta := len(args) == 3 && args[0] == "beta"
			if beta {
				args = args[1:]
			}
			if len(args) != 2 {
				return fmt.Errorf("usage: klaviyo schema <group> <command>, klaviyo schema beta <group> <command>, or klaviyo schema --all")
			}
			op := findOp(beta, args[0], args[1])
			if op == nil {
				return fmt.Errorf("no command %q; find one with `klaviyo search <query>`", strings.Join(append(betaPrefix(beta), args...), " "))
			}
			return printJSON(cmd, newOpSchema(op))
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "describe every command as a JSON array")
	return cmd
}

func betaPrefix(beta bool) []string {
	if beta {
		return []string{"beta"}
	}
	return nil
}

// bodyFieldRequired reports whether a body attribute is required. The
// generator marks required attributes only in the help text, as a trailing
// "(required)".
func bodyFieldRequired(f bodyFieldSpec) bool {
	return strings.HasSuffix(strings.TrimSpace(f.Help), "(required)")
}

// bodyFlagsComplete reports whether the body flags alone can build a valid
// body: true with no body, false with a body but no flags (raw --data only),
// and nil (unknown) otherwise. The op tables don't record which attributes
// and relationships the flags cover, so "has flags" is not claimed as
// complete.
func bodyFlagsComplete(op *opSpec) *bool {
	switch {
	case !op.HasBody:
		complete := true
		return &complete
	case len(op.Body) == 0:
		complete := false
		return &complete
	}
	return nil
}
