package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/voska/loby/internal/client"
	"github.com/voska/loby/internal/errfmt"
)

const (
	bulkUSCommand   = "bulk_us_verifications"
	bulkUSPath      = "/bulk/us_verifications"
	bulkUSBatchSize = 20
)

// BulkCmd implements Lob's two documented bulk-verification endpoints. Lob does
// not currently expose a public async-CSV verification API — the historical
// `us_csv_verifications` resource is unlisted in `lob-api-public.yml`. If/when
// Lob re-publishes it, add a `csv` subcommand here.
type BulkCmd struct {
	US   BulkUSCmd   `cmd:"" help:"Verify US addresses in batches of up to 20 and combine the results."`
	Intl BulkIntlCmd `cmd:"" help:"Bulk international address verifications (synchronous, ≤100 addresses)."`
}

// BulkUSCmd verifies US addresses in batches and combines the results.
type BulkUSCmd struct {
	Addresses string `help:"JSON array of address objects (or @file.json)." required:""`
	Case      string `help:"Case transformation." enum:"upper,proper,default" default:"default"`
}

// Run verifies the supplied addresses.
func (c *BulkUSCmd) Run(g *Globals) error {
	body, err := parseJSONArg(c.Addresses)
	if err != nil {
		return errfmt.Wrap(errfmt.UsageError, err)
	}
	addresses, ok := body.([]any)
	if !ok || len(addresses) == 0 {
		return errfmt.Wrap(errfmt.UsageError, errors.New("--addresses must be a non-empty JSON array"))
	}
	q := url.Values{}
	if c.Case != "" && c.Case != "default" {
		q.Set("case", c.Case)
	}
	if len(addresses) <= bulkUSBatchSize {
		out := map[string]any{}
		return execCreateWithQuery(g, bulkUSCommand, bulkUSPath, q, map[string]any{"addresses": addresses}, &out)
	}
	if g.DryRun {
		var previews []map[string]any
		for batch := range slices.Chunk(addresses, bulkUSBatchSize) {
			previews = append(previews, createPreview(bulkUSPath, q, map[string]any{"addresses": batch}))
		}
		return g.Writer().Render(previews)
	}
	return runBulkUSBatches(g, q, addresses)
}

func runBulkUSBatches(g *Globals, q url.Values, addresses []any) error {
	cl, err := g.LobClient()
	if err != nil {
		return err
	}
	runKey := g.IdempotencyKey
	if runKey == "" {
		runKey, err = client.IdempotencyKey(bulkUSCommand, map[string]string{"case": q.Get("case")}, addresses, true)
		if err != nil {
			return err
		}
	}

	results := make([]json.RawMessage, 0, len(addresses))
	hasErrors := false
	replayed := false
	for batch := range slices.Chunk(addresses, bulkUSBatchSize) {
		start := len(results)
		// Include the offset so two identical batches use different keys.
		key, err := client.IdempotencyKey(bulkUSCommand+".batch", map[string]string{
			"key": runKey, "offset": strconv.Itoa(start),
		}, nil, true)
		if err != nil {
			return err
		}
		var out struct {
			Addresses []json.RawMessage `json:"addresses"`
			Errors    *bool             `json:"errors"`
		}
		resp, err := cl.Do(g.Context(), &client.Request{
			Method:         http.MethodPost,
			Path:           bulkUSPath,
			Query:          q,
			Body:           map[string]any{"addresses": batch},
			Out:            &out,
			IdempotencyKey: key,
		})
		if err != nil {
			return fmt.Errorf("addresses %d-%d: %w", start+1, start+len(batch), err)
		}
		if len(out.Addresses) != len(batch) || out.Errors == nil {
			return fmt.Errorf("addresses %d-%d: incomplete Lob response (%d results, want %d, errors flag present: %t)",
				start+1, start+len(batch), len(out.Addresses), len(batch), out.Errors != nil)
		}
		results = append(results, out.Addresses...)
		hasErrors = hasErrors || *out.Errors
		replayed = replayed || resp.Replayed
	}
	writer := g.Writer()
	if replayed {
		writer.Notice("idempotent replay (Lob returned a cached batch response)")
	}
	return writer.Render(map[string]any{"addresses": results, "errors": hasErrors})
}

// BulkIntlCmd posts up to 100 addresses to POST /bulk/intl_verifications.
type BulkIntlCmd struct {
	Addresses string `help:"JSON array of address objects (or @file.json)." required:""`
}

// Run sends the request.
func (c *BulkIntlCmd) Run(g *Globals) error {
	body, err := parseJSONArg(c.Addresses)
	if err != nil {
		return errfmt.Wrap(errfmt.UsageError, err)
	}
	out := map[string]any{}
	return execCreateWithQuery(g, "bulk_intl_verifications", "/bulk/intl_verifications", url.Values{}, map[string]any{"addresses": body}, &out)
}
