package session

import (
	"context"
	"github.com/VaalaCat/go-desktop/desktop"
)

type virtualOutputRequest struct {
	ID      string
	Enabled *bool
}

func (c *Client) VirtualOutputs(ctx context.Context) ([]desktop.VirtualOutput, error) {
	var out []desktop.VirtualOutput
	e := c.jsonCall(ctx, FeatureVirtualOutputs, listVirtualOutputs, nil, &out)
	return out, e
}
func (c *Client) SetVirtualOutputEnabled(ctx context.Context, id string, enabled bool) error {
	if id == "" || len(id) > 1024 {
		return ErrProtocol
	}
	return c.jsonCall(ctx, FeatureVirtualOutputManagement, setVirtualOutput, virtualOutputRequest{ID: id, Enabled: &enabled}, nil)
}
