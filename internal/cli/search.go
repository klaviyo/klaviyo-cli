package cli

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"
)

// Per-field scores for one query token. A token scores its best field
// rather than the sum, so every command in a matching group ties and the
// canonical CRUD order decides, instead of oddly named siblings winning.
const (
	scoreExact       = 100 // token is the whole group or command name
	scoreNameWord    = 30
	scoreNameSub     = 15
	scoreGroupSub    = 40
	scoreOpIDWord    = 20
	scoreOpIDSub     = 10
	scoreSummaryWord = 12
	scoreSummarySub  = 6
	scorePathWord    = 10
	scorePathSub     = 5
	scoreDescription = 2
	scorePhrase      = 200 // whole query is the command, with or without its group
)

const defaultSearchLimit = 20

// crudOrder ranks the canonical command names ahead of the rest on ties.
var crudOrder = map[string]int{"list": 0, "get": 1, "create": 2, "update": 3, "delete": 4}

// searchDoc is an operation's searchable text, lowercased and split once.
type searchDoc struct {
	op          *opSpec
	groupWords  []string
	nameWords   []string
	opIDWords   []string
	summary     string
	summaryWord []string
	path        string
	pathWords   []string
	description string
}

type searchHit struct {
	doc   *searchDoc
	score int
}

// searchWords lowercases s and splits it into words on anything that is not
// a letter or digit, so "send-campaign", "send_campaign" and "/api/send"
// tokenize alike. A trailing plural "s" is dropped so "webhook" finds
// "webhooks"; it is applied to queries and fields alike.
func searchWords(s string) []string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for i, w := range words {
		if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
			words[i] = w[:len(w)-1]
		}
	}
	return words
}

func newSearchDoc(op *opSpec) *searchDoc {
	path := strings.ToLower(op.Path)
	return &searchDoc{
		op:          op,
		groupWords:  searchWords(op.Group),
		nameWords:   searchWords(op.Name),
		opIDWords:   searchWords(op.OpID),
		summary:     strings.ToLower(op.Summary),
		summaryWord: searchWords(op.Summary),
		path:        path,
		pathWords:   searchWords(strings.TrimPrefix(path, "/api")),
		description: strings.ToLower(op.Description),
	}
}

func joinedWords(words []string) string { return strings.Join(words, " ") }

// tokenScore returns the best score of token across the doc's fields, or 0
// when it appears nowhere.
func (d *searchDoc) tokenScore(token string) int {
	best := 0
	consider := func(score int, ok bool) {
		if ok && score > best {
			best = score
		}
	}
	consider(scoreExact, slices.Contains(d.groupWords, token))
	consider(scoreGroupSub, strings.Contains(joinedWords(d.groupWords), token))
	consider(scoreExact, len(d.nameWords) == 1 && d.nameWords[0] == token)
	consider(scoreNameWord, slices.Contains(d.nameWords, token))
	consider(scoreNameSub, strings.Contains(joinedWords(d.nameWords), token))
	consider(scoreOpIDWord, slices.Contains(d.opIDWords, token))
	consider(scoreOpIDSub, strings.Contains(joinedWords(d.opIDWords), token))
	consider(scoreSummaryWord, slices.Contains(d.summaryWord, token))
	consider(scoreSummarySub, strings.Contains(d.summary, token))
	consider(scorePathWord, slices.Contains(d.pathWords, token))
	consider(scorePathSub, strings.Contains(d.path, token))
	consider(scoreDescription, strings.Contains(d.description, token))
	return best
}

// score ranks the doc against the query tokens. With requireAll, a token
// that matches nothing disqualifies the doc (score 0); otherwise matching
// tokens just add up.
func (d *searchDoc) score(tokens []string, requireAll bool) int {
	total := 0
	for _, t := range tokens {
		s := d.tokenScore(t)
		if s == 0 && requireAll {
			return 0
		}
		total += s
	}
	phrase := joinedWords(tokens)
	name := joinedWords(d.nameWords)
	if total > 0 && (phrase == name || phrase == joinedWords(d.groupWords)+" "+name) {
		total += scorePhrase
	}
	return total
}

// rankOps returns operations matching query, best first. Every query word
// must match somewhere; when none do, it falls back to ops matching any word.
func rankOps(query string) []*opSpec {
	tokens := searchWords(query)
	if len(tokens) == 0 {
		return nil
	}
	docs := make([]*searchDoc, 0, len(resourceOps)+len(betaResourceOps))
	for _, op := range allOps() {
		docs = append(docs, newSearchDoc(op))
	}
	hits := scoreDocs(docs, tokens, true)
	if len(hits) == 0 {
		hits = scoreDocs(docs, tokens, false)
	}
	slices.SortFunc(hits, compareHits)
	ops := make([]*opSpec, len(hits))
	for i, h := range hits {
		ops[i] = h.doc.op
	}
	return ops
}

func scoreDocs(docs []*searchDoc, tokens []string, requireAll bool) []searchHit {
	var hits []searchHit
	for _, d := range docs {
		if s := d.score(tokens, requireAll); s > 0 {
			hits = append(hits, searchHit{doc: d, score: s})
		}
	}
	return hits
}

// compareHits orders by score, then canonical CRUD names, then stable before
// beta, then command path, so results are deterministic.
func compareHits(a, b searchHit) int {
	if c := cmp.Compare(b.score, a.score); c != 0 {
		return c
	}
	if c := cmp.Compare(crudRank(a.doc.op), crudRank(b.doc.op)); c != 0 {
		return c
	}
	if a.doc.op.Beta != b.doc.op.Beta {
		if a.doc.op.Beta {
			return 1
		}
		return -1
	}
	return cmp.Compare(opCommandPath(a.doc.op), opCommandPath(b.doc.op))
}

func crudRank(op *opSpec) int {
	if rank, ok := crudOrder[op.Name]; ok {
		return rank
	}
	return len(crudOrder)
}

func newSearchCmd() *cobra.Command {
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "search <query>...",
		Short: "Find commands by keyword",
		Long: `Search every command, stable and beta, by keyword. Words match a command's
group, name, operation ID, summary, and path (and, lightly, its description),
case-insensitively. Exact command and group names rank first.

On a terminal the results are a table; when piped, or with --json, they are
a JSON array with each command's summary, method, path, scopes, rate limits,
risk tier and docs link. --jq filters that array. See a command's --help for
its flags.`,
		Example: `  klaviyo search webhook
  klaviyo search send campaign
  klaviyo search "bulk delete" --json`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.Join(args, " ")
			ops := rankOps(query)
			if len(ops) == 0 {
				return fmt.Errorf("no commands match %q; try fewer or different words", query)
			}
			w := cmd.OutOrStdout()
			table := !asJSON && opts.jq == "" && shouldRenderTable(w)
			// The default limit keeps a terminal readable; scripts and agents
			// get every match unless they ask for fewer, so JSON is never
			// silently cut short.
			if !table && !cmd.Flags().Changed("limit") {
				limit = 0
			}
			total := len(ops)
			if limit > 0 && len(ops) > limit {
				ops = ops[:limit]
			}
			if hidden := total - len(ops); hidden > 0 {
				defer fmt.Fprintf(cmd.ErrOrStderr(), "... %d more. Use --limit 0 for all.\n", hidden)
			}
			if table {
				renderSearchTable(w, ops)
				return nil
			}
			results := make([]searchResult, len(ops))
			for i, op := range ops {
				results[i] = newSearchResult(op)
			}
			return printJSON(cmd, results)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", defaultSearchLimit, "maximum results to show; 0 for all (JSON output shows all unless set)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print results as a JSON array (the default when piped)")
	return cmd
}

// renderSearchTable prints results as COMMAND METHOD PATH SCOPE LIMIT, with
// beta commands marked.
func renderSearchTable(w io.Writer, ops []*opSpec) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "COMMAND\tMETHOD\tPATH\tSCOPE\tLIMIT")
	for _, op := range ops {
		command := opCommandPath(op)
		if op.Beta {
			command += " [BETA]"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", command, op.Method, op.Path, scopeCell(op), limitCell(op))
	}
	_ = tw.Flush()
}

// scopeCell is the first required scope, with "+N" for any others.
func scopeCell(op *opSpec) string {
	scopes, _ := parseScopes(op.Description)
	switch len(scopes) {
	case 0:
		return "-"
	case 1:
		return scopes[0]
	}
	return fmt.Sprintf("%s +%d", scopes[0], len(scopes)-1)
}

// limitCell is the default rate limit as "burst, steady", e.g. "1/s, 15/m".
func limitCell(op *opSpec) string {
	limits := parseRateLimits(op.Description)
	if limits == nil {
		return "-"
	}
	return limits.Burst + ", " + limits.Steady
}
