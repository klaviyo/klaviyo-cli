package cli

import (
	"bufio"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// ErrAborted is returned when the user declines a confirmation prompt. The
// CLI has already printed "Aborted.", so callers should exit non-zero
// without printing it again.
var ErrAborted = errors.New("aborted")

// confirmRisk gates a request by its risk tier. Low risk never prompts.
// With --yes nothing prompts. Otherwise medium and high risk prompt in an
// interactive terminal; without one, high risk is refused and medium runs.
func confirmRisk(cmd *cobra.Command, req requestSpec) error {
	tier := requestRisk(req)
	if tier == riskLow || opts.yes {
		return nil
	}
	if !isInteractive(cmd) {
		if tier == riskHigh {
			return fmt.Errorf("%s is high risk. Pass --yes to run it without a prompt.", requestLabel(cmd, req)) //nolint:revive,staticcheck // exact wording is specified
		}
		return nil
	}
	return promptToContinue(cmd, requestLabel(cmd, req))
}

// requestRisk returns the risk tier of a request: by operation for generated
// commands, by method and path for raw `klaviyo api` calls.
func requestRisk(req requestSpec) riskTier {
	if req.Op != nil {
		return riskForOp(req.Op)
	}
	return riskForRequest(req.Method, req.Path)
}

// isInteractive reports whether a person can answer a prompt: stdin is a
// terminal and is not being consumed as the request body (`-d -`).
func isInteractive(cmd *cobra.Command) bool {
	return stdinIsTTY() && !bodyReadFromStdin(cmd)
}

// bodyReadFromStdin reports whether the command's body came from `-d -`.
func bodyReadFromStdin(cmd *cobra.Command) bool {
	data, err := cmd.Flags().GetStringArray("data")
	return err == nil && len(data) == 1 && data[0] == "-"
}

// commandPath returns the command's path without the root name, e.g.
// "campaigns send-campaign".
func commandPath(cmd *cobra.Command) string {
	return strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
}

// requestLabel names the request in risk messages: the command path, plus
// the method and path for raw `klaviyo api` calls, whose command path alone
// ("api") says nothing about what is being sent.
func requestLabel(cmd *cobra.Command, req requestSpec) string {
	if req.Op == nil {
		return fmt.Sprintf("%s %s %s", commandPath(cmd), req.Method, req.Path)
	}
	return commandPath(cmd)
}

// promptToContinue asks on stderr and reads the answer from the command's
// stdin, so it works while stdout is piped (for example into --jq). Only
// "y" or "yes" proceeds.
func promptToContinue(cmd *cobra.Command, action string) error {
	stderr := cmd.ErrOrStderr()
	fmt.Fprintf(stderr, "%s may be hard to undo.\nContinue? [y/N] ", action)
	answer, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	}
	fmt.Fprintln(stderr, "Aborted.")
	return ErrAborted
}

// riskHelp is the --help line telling people and agents how a command's risk
// tier is gated, so they know before running it whether --yes is needed.
func riskHelp(tier riskTier) string {
	switch tier {
	case riskHigh:
		return "Risk: high. Prompts for confirmation in a terminal; without one, needs --yes."
	case riskMedium:
		return "Risk: medium. Prompts for confirmation in a terminal."
	}
	return ""
}
