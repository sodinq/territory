package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// MigrationReport counts what a stored-record migration changed.
type MigrationReport struct {
	From           string         `json:"from"`
	To             string         `json:"to"`
	Migrated       map[string]int `json:"migrated"`
	AlreadyCurrent int            `json:"alreadyCurrent"`
	Skipped        int            `json:"skipped"`
}

// Migrate rewrites stored records from the deprecated API version to the
// canonical one and returns the per-kind counts.
func (c *Client) Migrate(ctx context.Context) (*MigrationReport, error) {
	payload, err := c.do(ctx, http.MethodPost, "/upgrade/migrate", nil)
	if err != nil {
		return nil, err
	}
	var report MigrationReport
	if err := json.Unmarshal(payload, &report); err != nil {
		return nil, fmt.Errorf("client: decode migration report: %w", err)
	}
	if report.Migrated == nil {
		report.Migrated = map[string]int{}
	}
	return &report, nil
}
