// Package cli defines the klaviyo command tree.
package cli

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/api"
	"github.com/klaviyo/klaviyo-cli/internal/config"
	"github.com/klaviyo/klaviyo-cli/internal/keyring"
)

// Set at release time via goreleaser ldflags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type globalOpts struct {
	account  string
	apiKey   string
	revision string
	jq       string
	verbose  bool
	dryRun   bool
	yes      bool
}

var opts globalOpts

// Execute runs the root command, checking for newer releases in the
// background and printing a notice to stderr when one exists.
func Execute() error {
	var updateCh <-chan string
	if shouldCheckForUpdate() {
		updateCh = startUpdateCheck()
	}
	err := newRootCmd().Execute()
	if updateCh != nil {
		maybeNotifyUpdate(updateCh)
	}
	return err
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		PersistentPreRunE: rejectUnsupportedDryRun,
		Use:               "klaviyo",
		Short:             "Manage Klaviyo from the command line",
		Long: `The Klaviyo CLI wraps the Klaviyo API: authenticate once per account,
then call any endpoint or resource command against it.

Get started:
  klaviyo auth login          # store an API key for an account (interactive)
  klaviyo metrics list        # typed commands for every API operation
  klaviyo lists create --name Newsletter   # body attributes are flags
  klaviyo api /api/metrics/   # or call any endpoint directly

In scripts, CI, or agents, skip login and set KLAVIYO_API_KEY instead —
no stored account needed.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		// A non-empty Version makes cobra register --version on the root
		// (with the -v shorthand, which no other root flag claims); the
		// template makes it print the same line as `klaviyo version`.
		Version: version,
	}
	root.SetVersionTemplate(versionString())

	pf := root.PersistentFlags()
	pf.StringVarP(&opts.account, "account", "a", "", "named account to use (default: KLAVIYO_ACCOUNT env, then configured default)")
	pf.StringVar(&opts.apiKey, "api-key", "", "private API key, bypassing stored accounts (prefer KLAVIYO_API_KEY env)")
	pf.StringVar(&opts.revision, "revision", "", "API revision header (default "+api.DefaultRevision+")")
	pf.StringVar(&opts.jq, "jq", "", "filter the JSON response through a jq expression (built in, no jq install needed)")
	pf.BoolVar(&opts.verbose, "verbose", false, "log each request, retry, and response's status and headers to stderr")
	pf.BoolVar(&opts.dryRun, "dry-run", false, "print the request that would be sent, with the API key redacted, and send nothing")
	pf.BoolVarP(&opts.yes, "yes", "y", false, "skip confirmation prompts; required for high-risk commands when stdin is not a terminal")

	// Only errors on a programmer mistake (unknown flag name); never exit
	// from a constructor.
	_ = root.RegisterFlagCompletionFunc("account", completeAccountNames)

	root.AddCommand(newAuthCmd(), newAPICmd(), newConfigCmd(), newOpenCmd(), newDocsCmd(), newVersionCmd())
	root.AddCommand(newSearchCmd())
	root.AddCommand(newSchemaCmd())
	addResourceCmds(root)
	return root
}

// completeAccountNames shell-completes configured account names.
func completeAccountNames(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	cfg, err := config.Load()
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	names := make([]string, 0, len(cfg.Accounts))
	for _, name := range slices.Sorted(maps.Keys(cfg.Accounts)) {
		names = append(names, fmt.Sprintf("%s\t%s", name, cfg.Accounts[name].Organization))
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

// resolveAccountName returns the effective account name, which may be empty
// when the key comes from a flag or environment variable.
func resolveAccountName(cfg *config.Config) string {
	if opts.account != "" {
		return opts.account
	}
	if env := os.Getenv("KLAVIYO_ACCOUNT"); env != "" {
		return env
	}
	return cfg.DefaultAccount
}

// resolveKey returns the API key to use, in precedence order:
// --api-key flag, KLAVIYO_API_KEY env, then the selected account's stored
// key.
func resolveKey() (string, error) {
	if opts.apiKey != "" {
		return opts.apiKey, nil
	}
	if env := os.Getenv("KLAVIYO_API_KEY"); env != "" {
		return env, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return "", err
	}
	name := resolveAccountName(cfg)
	if name == "" {
		return "", errors.New("no account configured; run `klaviyo auth login` or set KLAVIYO_API_KEY")
	}
	acct, ok := cfg.Accounts[name]
	if !ok {
		return "", fmt.Errorf("unknown account %q; run `klaviyo auth list`", name)
	}
	if acct.KeyStorage == config.KeyStorageKeyring {
		key, err := keyring.Get(name)
		if err == keyring.ErrNotFound {
			return "", fmt.Errorf("account %q key is missing from the OS keychain; re-run `klaviyo auth login --account %s`", name, name)
		}
		if err != nil {
			return "", fmt.Errorf("reading key for account %q from OS keychain: %w (set KLAVIYO_API_KEY to bypass)", name, err)
		}
		return key, nil
	}
	if acct.APIKey == "" {
		return "", fmt.Errorf("no stored key for account %q; re-run `klaviyo auth login --account %s`", name, name)
	}
	return acct.APIKey, nil
}

// newClient builds an API client for the selected account. Only --dry-run
// tolerates a missing key: it falls back to a placeholder (and warns) since
// nothing is sent.
func newClient() (*api.Client, error) {
	key, err := resolveKey()
	if err != nil {
		if !opts.dryRun {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "Warning: no API key found (%v); using a placeholder key for the dry run.\n", err)
		key = dryRunPlaceholderKey
	}
	c := api.NewClient(key, opts.revision, version)
	if opts.verbose {
		c.Verbose = os.Stderr
	}
	return c, nil
}
