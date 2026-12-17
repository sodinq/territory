package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// Backup exports every record under /territory as a backup document.
func (c *Client) Backup(ctx context.Context) ([]byte, error) {
	payload, err := c.do(ctx, http.MethodGet, "/backup", nil)
	if err != nil {
		return nil, err
	}
	return payload, nil
}

// Restore replaces the cluster's records with a backup document. force is
// required when the cluster already holds records.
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
