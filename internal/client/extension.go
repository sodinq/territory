package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	pathpkg "path"
	"strings"

	"github.com/sodinq/territory/internal/extension"
)

type PackageFile struct {
	Name    string
	Content []byte
}

type ExtensionPackage struct {
	Manifest  []byte
	Signature string
	Files     []PackageFile
}

func (c *Client) DownloadExtension(ctx context.Context, id, version string) (*ExtensionPackage, error) {
	path, err := c.pathFor(ctx, "extensions", id, "package")
	if err != nil {
		return nil, err
	}
	if version != "" {
		path += "?version=" + url.QueryEscape(version)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("client: download extension %s: %w", id, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, decodeError(response)
	}
	mediaType, params, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, fmt.Errorf("client: extension download for %s is not multipart/form-data", id)
	}
	reader := multipart.NewReader(io.LimitReader(response.Body, extension.MaxPackageBytes+(1<<20)), params["boundary"])
	pkg := &ExtensionPackage{}
	total := 0
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("client: read extension package: %w", err)
		}
		switch {
		case part.FormName() == "manifest":
			data, err := io.ReadAll(io.LimitReader(part, 64<<10+1))
			if err != nil {
				return nil, fmt.Errorf("client: read manifest: %w", err)
			}
			pkg.Manifest = data
		case part.FormName() == "signature":
			data, err := io.ReadAll(io.LimitReader(part, 4096))
			if err != nil {
				return nil, fmt.Errorf("client: read signature: %w", err)
			}
			pkg.Signature = string(bytes.TrimSpace(data))
		case part.FileName() != "":
			name := part.Header.Get("X-Territory-Path")
			if name == "" {
				name = part.FileName()
			}
			data, err := io.ReadAll(io.LimitReader(part, int64(extension.MaxPackageBytes-total)+1))
			if err != nil {
				return nil, fmt.Errorf("client: read %s: %w", name, err)
			}
			total += len(data)
			if total > extension.MaxPackageBytes {
				return nil, fmt.Errorf("client: extension package %s is larger than %d bytes", id, extension.MaxPackageBytes)
			}
			pkg.Files = append(pkg.Files, PackageFile{Name: name, Content: data})
		}
		_ = part.Close()
	}
	if len(pkg.Manifest) == 0 {
		return nil, fmt.Errorf("client: extension package %s has no manifest", id)
	}
	return pkg, nil
}

func (c *Client) InstallExtension(ctx context.Context, id string, manifest []byte, files []PackageFile) (json.RawMessage, int, error) {
	return c.InstallExtensionWithSignature(ctx, id, manifest, files, "")
}

func (c *Client) InstallExtensionWithSignature(ctx context.Context, id string, manifest []byte, files []PackageFile, signature string) (json.RawMessage, int, error) {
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
	if signature != "" {
		if err := writer.WriteField("signature", strings.TrimSpace(signature)); err != nil {
			return nil, 0, err
		}
	}
	for _, file := range files {
		header := make(textproto.MIMEHeader)
		disposition := mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": pathpkg.Base(file.Name)})
		header.Set("Content-Disposition", disposition)
		header.Set("Content-Type", "application/octet-stream")
		header.Set("X-Territory-Path", file.Name)
		part, err := writer.CreatePart(header)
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
