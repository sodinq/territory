package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

func (c *Client) Backup(ctx context.Context) ([]byte, error) {
	payload, err := c.do(ctx, http.MethodGet, "/backup", nil)
	if err != nil {
		return nil, err
	}
	return payload, nil
}

func (c *Client) Restore(ctx context.Context, document []byte, force bool) (int, error) {
	path := "/backup/restore"
	if force {
		path += "?force=true"
	}
	payload, err := c.do(ctx, http.MethodPost, path, document)
	if err != nil {
		return 0, err
	}
	var result struct {
		Restored int `json:"restored"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		return 0, fmt.Errorf("client: decode restore response: %w", err)
	}
	return result.Restored, nil
}

// RestoreReport describes a dry-run restore validation without writing.
type RestoreReport struct {
	DryRun       bool `json:"dryRun"`
	Valid        bool `json:"valid"`
	Records      int  `json:"records"`
	Existing     int  `json:"existing"`
	WouldForce   bool `json:"wouldForce"`
	WouldReplace bool `json:"wouldReplace"`
}

// DryRunRestore validates a backup document against the cluster without writing.
func (c *Client) DryRunRestore(ctx context.Context, document []byte) (*RestoreReport, error) {
	payload, err := c.do(ctx, http.MethodPost, "/backup/restore?dryRun=true", document)
	if err != nil {
		return nil, err
	}
	var report RestoreReport
	if err := json.Unmarshal(payload, &report); err != nil {
		return nil, fmt.Errorf("client: decode restore dry-run report: %w", err)
	}
	return &report, nil
}
