package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// docsBaseURL is the developer docs origin; tests point it at httptest.
var docsBaseURL = "https://developers.klaviyo.com"

var docsHTTPClient = &http.Client{Timeout: 30 * time.Second}

// maxDocsBytes bounds a fetched page so a misbehaving server cannot exhaust
// memory.
const maxDocsBytes = 8 << 20

var docSlugPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// llmsEntryPattern matches one Markdown list entry of llms.txt:
// "- [Title](https://host/en/docs/<slug>.md): description".
var llmsEntryPattern = regexp.MustCompile(`^\s*[-*]\s+\[([^\]]*)\]\(([^)\s]+)\)\s*:?\s*(.*)$`)

// docEntry is one guide listed in llms.txt.
type docEntry struct {
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

func newDocsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "docs <slug>",
		Short: "Read Klaviyo API reference and guides in the terminal",
		Long: `Print Klaviyo developer documentation as Markdown.

Examples:
  klaviyo docs api profiles list          # API reference for a command
  klaviyo docs api beta folders list      # beta API reference
  klaviyo docs api profiles list --url    # print the page URL, no network call
  klaviyo docs search webhook             # find guides
  klaviyo docs working_with_system_webhooks`,
		Args: cobra.MaximumNArgs(1),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return completeDocSlugs(cmd.Context(), toComplete), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			slug := strings.TrimSuffix(args[0], ".md")
			if !docSlugPattern.MatchString(slug) {
				return fmt.Errorf("invalid docs slug %q; run `klaviyo docs search <query>`", args[0])
			}
			pageURL := docsBaseURL + "/en/docs/" + slug + ".md"
			status, body, err := fetchDocs(cmd.Context(), pageURL)
			if err != nil {
				return err
			}
			switch status {
			case http.StatusOK:
				printDocsText(cmd.OutOrStdout(), string(body))
				return nil
			case http.StatusNotFound:
				return fmt.Errorf("no docs page %q; run `klaviyo docs search <query>`", slug)
			}
			return fmt.Errorf("fetching %s: HTTP %d", pageURL, status)
		},
	}
	cmd.AddCommand(newDocsAPICmd(), newDocsSearchCmd())
	return cmd
}

func newDocsAPICmd() *cobra.Command {
	var urlOnly bool
	cmd := &cobra.Command{
		Use:   "api [beta] <group> <command>",
		Short: "Print the API reference page for a command",
		Long: `Print the API reference page for a command as Markdown.

Examples:
  klaviyo docs api profiles list
  klaviyo docs api beta folders list
  klaviyo docs api campaigns create --url`,
		Args: cobra.RangeArgs(2, 3),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			return completeDocsAPIArgs(args), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			op, err := findDocsOp(args)
			if err != nil {
				return err
			}
			pageURL := fmt.Sprintf("%s/en/reference/%s", docsBaseURL, op.OpID)
			w := cmd.OutOrStdout()
			if urlOnly {
				fmt.Fprintln(w, pageURL)
				return nil
			}
			status, body, err := fetchDocs(cmd.Context(), pageURL+".md")
			if err != nil {
				return err
			}
			switch status {
			case http.StatusOK:
				printDocsText(w, strings.TrimRight(string(body), "\n")+"\n\nSource: "+pageURL+".md")
				return nil
			case http.StatusNotFound:
				// A few operations have no docs page yet; the spec text is
				// the best remaining reference, so this is not a failure.
				fmt.Fprintf(cmd.ErrOrStderr(), "note: the docs page for %s is missing; showing the API spec description\n", op.OpID)
				printDocsText(w, "# "+op.Summary+"\n\n"+op.Description+"\n\nURL: "+pageURL)
				return nil
			}
			return fmt.Errorf("fetching %s.md: HTTP %d", pageURL, status)
		},
	}
	cmd.Flags().BoolVar(&urlOnly, "url", false, "print the docs page URL instead of its content (no network call)")
	return cmd
}

func newDocsSearchCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "search <query...>",
		Short: "Search documentation guides by title, slug, and description",
		Long: `Search the guides listed in the Klaviyo docs index. Every word of the query
must match the title, slug, or description (case-insensitive).

On a terminal results print as a table; otherwise as a JSON array, which
--jq can filter. Read a result with: klaviyo docs <slug>`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entries, err := fetchDocEntries(cmd.Context())
			if err != nil {
				return err
			}
			matches := filterDocEntries(entries, strings.Fields(strings.Join(args, " ")))
			return printDocEntries(cmd, matches)
		},
	}
}

// fetchDocs GETs a docs URL. The docs site returns 404 with a Markdown body
// for missing pages, so callers must branch on the status, not the content
// type.
func fetchDocs(ctx context.Context, pageURL string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "klaviyo-cli/"+version)
	req.Header.Set("Accept", "text/markdown, text/plain;q=0.9, */*;q=0.1")
	resp, err := docsHTTPClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("fetching %s: %w", pageURL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDocsBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("reading %s: %w", pageURL, err)
	}
	return resp.StatusCode, body, nil
}

// printDocsText prints server-supplied Markdown, neutralizing terminal
// control sequences when writing to an interactive terminal.
func printDocsText(w io.Writer, text string) {
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if shouldRenderTable(w) {
		text = sanitizeTerminal(text)
	}
	fmt.Fprintln(w, text)
}

// findDocsOp resolves `[beta] <group> <command>` args to a generated op.
func findDocsOp(args []string) (*opSpec, error) {
	ops := resourceOps
	if len(args) == 3 {
		if args[0] != "beta" {
			return nil, fmt.Errorf("unexpected argument %q; usage: klaviyo docs api [beta] <group> <command>", args[2])
		}
		ops, args = betaResourceOps, args[1:]
	}
	for i := range ops {
		if ops[i].Group == args[0] && ops[i].Name == args[1] && ops[i].OpID != "" {
			return &ops[i], nil
		}
	}
	return nil, fmt.Errorf("unknown command %q; try `klaviyo search` to find the right one", strings.Join(args, " "))
}

// completeDocsAPIArgs completes `[beta] <group> <command>` positionally.
func completeDocsAPIArgs(args []string) []string {
	ops := resourceOps
	isBeta := len(args) > 0 && args[0] == "beta"
	if isBeta {
		ops, args = betaResourceOps, args[1:]
	}
	var out []string
	switch len(args) {
	case 0:
		for i := range ops {
			if !slices.Contains(out, ops[i].Group) {
				out = append(out, ops[i].Group)
			}
		}
		if !isBeta {
			out = append(out, "beta")
		}
	case 1:
		for i := range ops {
			if ops[i].Group == args[0] {
				out = append(out, ops[i].Name+"\t"+ops[i].Summary)
			}
		}
	}
	return out
}

// parseLLMSTxt extracts guide entries from the llms.txt Markdown index,
// skipping headings, prose, and links that are not /en/docs/<slug>.md pages.
func parseLLMSTxt(text string) []docEntry {
	var entries []docEntry
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		m := llmsEntryPattern.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		u, err := url.Parse(m[2])
		if err != nil {
			continue
		}
		rest, ok := strings.CutPrefix(u.Path, "/en/docs/")
		slug, isMarkdown := strings.CutSuffix(rest, ".md")
		if !ok || !isMarkdown || !docSlugPattern.MatchString(slug) {
			continue
		}
		entries = append(entries, docEntry{Slug: slug, Title: strings.TrimSpace(m[1]), Description: strings.TrimSpace(m[3])})
	}
	return entries
}

func fetchDocEntries(ctx context.Context) ([]docEntry, error) {
	indexURL := docsBaseURL + "/en/docs/llms.txt"
	status, body, err := fetchDocs(ctx, indexURL)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("fetching %s: HTTP %d", indexURL, status)
	}
	return parseLLMSTxt(string(body)), nil
}

// filterDocEntries keeps entries whose title, slug, or description contains
// every term, case-insensitively.
func filterDocEntries(entries []docEntry, terms []string) []docEntry {
	var out []docEntry
	for _, e := range entries {
		haystack := strings.ToLower(e.Title + " " + e.Slug + " " + e.Description)
		if !slices.ContainsFunc(terms, func(t string) bool { return !strings.Contains(haystack, strings.ToLower(t)) }) {
			out = append(out, e)
		}
	}
	return out
}

// printDocEntries renders search results as a table on terminals and as a
// JSON array otherwise (or whenever --jq is set).
func printDocEntries(cmd *cobra.Command, entries []docEntry) error {
	w := cmd.OutOrStdout()
	toTerminal := shouldRenderTable(w)
	if opts.jq == "" && toTerminal {
		if len(entries) == 0 {
			fmt.Fprintln(w, "No results")
			return nil
		}
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		for _, e := range entries {
			fmt.Fprintf(tw, "%s\t%s\n", sanitizeTerminal(e.Slug), sanitizeTerminal(e.Description))
		}
		return tw.Flush()
	}
	if entries == nil {
		entries = []docEntry{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entries); err != nil {
		return err
	}
	if opts.jq != "" {
		return applyJQ(w, buf.Bytes(), opts.jq, toTerminal)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, buf.Bytes(), "", "  "); err != nil {
		return err
	}
	fmt.Fprintln(w, pretty.String())
	return nil
}

// completeDocSlugs is best-effort: any failure yields no suggestions rather
// than an error in the user's shell.
func completeDocSlugs(ctx context.Context, prefix string) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entries, err := fetchDocEntries(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Slug, prefix) {
			out = append(out, e.Slug+"\t"+e.Title)
		}
	}
	return out
}
