package cli

import (
	"net/http"

	"github.com/voska/loby/internal/client"
	"github.com/voska/loby/internal/errfmt"
)

// AccountCmd retrieves the active account's remaining Lob Credits.
type AccountCmd struct{}

// Run sends the request.
func (c *AccountCmd) Run(g *Globals) error {
	out := map[string]any{}
	err := execGet(g, "/accounts/credits_balance", &out)
	apiErr := client.AsAPIError(err)
	if apiErr == nil || (apiErr.StatusCode != http.StatusUnauthorized && apiErr.StatusCode != http.StatusForbidden) {
		return err
	}
	return errfmt.Wrap(errfmt.ExitCodeOf(err), &client.APIError{
		StatusCode: apiErr.StatusCode,
		RequestID:  apiErr.RequestID,
		Message:    "credits balance requires credentials with access to this endpoint. Run `loby auth status --check` to verify access to the mailing API",
	})
}
