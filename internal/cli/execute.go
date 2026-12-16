package cli

import (
	"net/url"

	"github.com/spf13/cobra"

	"github.com/klaviyo/klaviyo-cli/internal/api"
)

// requestSpec is one fully resolved API request, shared by generated
// resource commands and the raw `api` command.
type requestSpec struct {
	Op       *opSpec // nil for raw `klaviyo api` calls
	Method   string
	Path     string
	Query    url.Values
	Body     []byte
	Paginate bool
}

// executeRequest is the single path every command's request takes: send it
// (following pagination when asked) and render the response.
func executeRequest(cmd *cobra.Command, client *api.Client, req requestSpec) error {
	if req.Paginate {
		return runPaginated(cmd, client, req.Path, req.Query)
	}
	resp, err := client.Do(cmd.Context(), req.Method, req.Path, req.Query, req.Body)
	if err != nil {
		return err
	}
	return printResponse(cmd, resp)
}
