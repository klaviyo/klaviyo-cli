// Command klaviyo is the Klaviyo CLI entrypoint.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/klaviyo/klaviyo-cli/internal/cli"
)

func main() {
	if err := cli.Execute(); err != nil {
		// A declined prompt has already printed "Aborted.".
		if !errors.Is(err, cli.ErrAborted) {
			fmt.Fprintln(os.Stderr, "Error:", err)
		}
		os.Exit(1)
	}
}
