package client

import (
	"context"
	"encoding/json"
	"fmt"
	v1 "github.com/sodinq/territory/api/v1"
	"io"
	"net/http"
	"net/url"
	"strconv"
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

// DownloadWorldSnapshot streams a snapshot archive from the API server into out.
func (c *Client) DownloadWorldSnapshot(ctx context.Context, name string, out io.Writer) (int64, error) {
	path, err := c.pathFor(ctx, "worldsnapshots", name, "archive")
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return 0, err
	}
	httpClient := &http.Client{Transport: c.http.Transport}
	response, err := httpClient.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		var status statusBody
		if json.Unmarshal(body, &status) == nil && status.Message != "" {
			return 0, &StatusError{Code: response.StatusCode, Reason: status.Reason, Message: status.Message}
		}
		return 0, fmt.Errorf("api error (%d): %s", response.StatusCode, string(body))
	}
	return io.Copy(out, response.Body)
}

type ImportReport struct {
	Name         string `json:"name"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"sizeBytes"`
	Deduplicated bool   `json:"deduplicated"`
}

// ImportWorldSnapshot streams an archive into the control-plane world store.
func (c *Client) ImportWorldSnapshot(ctx context.Context, workload string, ordinal int32, format, reason, sha256 string, size int64, body io.Reader) (*ImportReport, error) {
	query := url.Values{}
	query.Set("workload", workload)
	query.Set("ordinal", strconv.Itoa(int(ordinal)))
	if format != "" {
		query.Set("format", format)
	}
	if reason != "" {
		query.Set("reason", reason)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/apis/"+v1.GroupName+"/"+v1.Version+"/worldsnapshots/archive?"+query.Encode(), body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Snapshot-Sha256", sha256)
	request.Header.Set("X-Snapshot-Size", strconv.FormatInt(size, 10))
	httpClient := &http.Client{Transport: c.http.Transport}
	response, err := httpClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusCreated {
		var status statusBody
		if json.Unmarshal(payload, &status) == nil && status.Message != "" {
			return nil, &StatusError{Code: response.StatusCode, Reason: status.Reason, Message: status.Message}
		}
		return nil, fmt.Errorf("api error (%d): %s", response.StatusCode, string(payload))
	}
	var report ImportReport
	if err := json.Unmarshal(payload, &report); err != nil {
		return nil, fmt.Errorf("client: decode import report: %w", err)
	}
	return &report, nil
}
