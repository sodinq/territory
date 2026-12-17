package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
)

// PackageFile is one file of an extension package as uploaded.
type PackageFile struct {
	Name    string
	Content []byte
}

// InstallExtension uploads one package version: the manifest text and every
// file of the package. The server answers 201 when it created the Extension
// object and 200 when it updated an existing one (upgrade or re-install), so
// the returned status code tells the caller which happened.
func (c *Client) InstallExtension(ctx context.Context, id string, manifest []byte, files []PackageFile) (json.RawMessage, int, error) {
	path, err := c.pathFor(ctx, "extensions", id, "package")
	if err != nil {
		return nil, 0, err
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormField("manifest")
	if err != nil {
		return nil, 0, err
	}
	if _, err := part.Write(manifest); err != nil {
		return nil, 0, err
	}
	for _, file := range files {
		part, err := writer.CreateFormFile("file", file.Name)
		if err != nil {
			return nil, 0, err
		}
		if _, err := part.Write(file.Content); err != nil {
			return nil, 0, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, 0, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, &body)
	if err != nil {
		return nil, 0, err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return nil, 0, fmt.Errorf("client: upload extension %s: %w", id, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, response.StatusCode, decodeError(response)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, response.StatusCode, fmt.Errorf("client: read response: %w", err)
	}
	return json.RawMessage(payload), response.StatusCode, nil
}
