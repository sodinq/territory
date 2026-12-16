package client

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Logs opens an allocation's log stream. The caller closes the returned body.
// follow keeps the stream open; tail bounds the history replayed first.
func (c *Client) Logs(ctx context.Context, allocation string, tail int, follow bool) (io.ReadCloser, error) {
	path, err := c.pathFor(ctx, "allocations", allocation, "logs")
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	if tail > 0 {
		query.Set("tail", fmt.Sprint(tail))
	}
	if follow {
		query.Set("follow", "true")
	}
	if encoded := query.Encode(); encoded != "" {
		path += "?" + encoded
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	// A log stream is long-lived: it must not inherit the unary timeout.
	streaming := &http.Client{Transport: c.http.Transport}
	response, err := streaming.Do(request)
	if err != nil {
		return nil, fmt.Errorf("client: logs %s: %w", allocation, err)
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		return nil, decodeError(response)
	}
	return response.Body, nil
}
