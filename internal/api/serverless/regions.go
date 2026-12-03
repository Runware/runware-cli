package serverless

import (
	"context"
	"fmt"
	"net/http"

	"github.com/runware/runware-cli/internal/api/serverless/gen"
	"github.com/runware/runware-cli/internal/api/transport"
)

// Region is a region the organization may choose for an app.
type Region = gen.Region

// ListRegions returns the organization's allowed regions.
func (c *Client) ListRegions(ctx context.Context) ([]Region, error) {
	if c.apiKey == "" {
		return nil, transport.ErrNoAPIKey
	}
	resp, err := c.inner.ListRegionsWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("list regions: %w", err)
	}
	c.logResponse(ctx, resp.HTTPResponse, resp.Body)
	if resp.StatusCode() != http.StatusOK {
		return nil, problemFromBody(resp.Body, resp.StatusCode())
	}
	if resp.JSON200 == nil {
		return nil, fmt.Errorf("list regions: empty 200 response")
	}
	return resp.JSON200.Data, nil
}
