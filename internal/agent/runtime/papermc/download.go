package papermc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sodinq/territory/internal/version"
)

const DefaultAPI = "https://fill.papermc.io/v3"

const (
	downloadAttempts   = 4
	downloadRetryDelay = 2 * time.Second
)

type Downloader struct {
	APIURL  string
	Project string
	Client  *http.Client
}

func (d *Downloader) client() *http.Client {
	if d.Client != nil {
		return d.Client
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (d *Downloader) apiURL() string {
	if d.APIURL != "" {
		return d.APIURL
	}
	return DefaultAPI
}

type build struct {
	ID        int    `json:"id"`
	Channel   string `json:"channel"`
	Downloads map[string]struct {
		Name      string `json:"name"`
		Checksums struct {
			SHA256 string `json:"sha256"`
		} `json:"checksums"`
		Size int64  `json:"size"`
		URL  string `json:"url"`
	} `json:"downloads"`
}

func (d *Downloader) Fetch(ctx context.Context, projectVersion, destDir string) (string, string, error) {
	if d.Project == "" {
		return "", "", fmt.Errorf("papermc: no project configured")
	}
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return "", "", fmt.Errorf("%s: create artifact cache %s: %w", d.Project, destDir, err)
	}
	if path, checksum, ok := preplaced(destDir, d.Project, projectVersion); ok {
		return path, checksum, nil
	}
	builds, err := d.builds(ctx, projectVersion)
	if err != nil {
		return "", "", err
	}
	selected, ok := newestStable(builds)
	if !ok {
		return "", "", fmt.Errorf("%s: no downloadable build for %s", d.Project, projectVersion)
	}
	download, ok := selected.Downloads["server:default"]
	if !ok {
		return "", "", fmt.Errorf("%s: build %d of %s has no server download", d.Project, selected.ID, projectVersion)
	}
	target := filepath.Join(destDir, download.Name)
	if info, err := os.Stat(target); err == nil && info.Size() == download.Size {
		if checksum, err := FileSHA256(target); err == nil && checksum == download.Checksums.SHA256 {
			return target, checksum, nil
		}
	}
	if err := d.download(ctx, download.URL, target, download.Checksums.SHA256); err != nil {
		return "", "", err
	}
	return target, download.Checksums.SHA256, nil
}

func (d *Downloader) builds(ctx context.Context, projectVersion string) ([]build, error) {
	url := fmt.Sprintf("%s/projects/%s/versions/%s/builds", strings.TrimSuffix(d.apiURL(), "/"), d.Project, projectVersion)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: list builds: %w", d.Project, err)
	}
	request.Header.Set("User-Agent", "territory/"+version.Version)
	response, err := d.client().Do(request)
	if err != nil {
		return nil, fmt.Errorf("%s: list builds: %w", d.Project, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: list builds for %s: %s", d.Project, projectVersion, response.Status)
	}
	var builds []build
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&builds); err != nil {
		return nil, fmt.Errorf("%s: decode build list: %w", d.Project, err)
	}
	return builds, nil
}

func newestStable(builds []build) (build, bool) {
	for _, candidate := range builds {
		if candidate.Channel == "STABLE" {
			return candidate, true
		}
	}
	if len(builds) == 0 {
		return build{}, false
	}
	return builds[0], true
}

func (d *Downloader) download(ctx context.Context, url, target, checksum string) error {
	temporary := target + ".part"
	var lastErr error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		if attempt > 1 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt-1) * downloadRetryDelay):
			}
		}
		lastErr = d.attempt(ctx, url, temporary)
		if lastErr == nil {
			break
		}
	}
	if lastErr != nil {
		return fmt.Errorf("%s: download %s: %w", d.Project, url, lastErr)
	}
	if checksum != "" {
		got, err := FileSHA256(temporary)
		if err != nil {
			return fmt.Errorf("%s: hash %s: %w", d.Project, temporary, err)
		}
		if got != checksum {
			_ = os.Remove(temporary)
			return fmt.Errorf("%s: checksum mismatch for %s: got %s, want %s", d.Project, url, got, checksum)
		}
	}
	if err := os.Rename(temporary, target); err != nil {
		return fmt.Errorf("%s: move %s into place: %w", d.Project, target, err)
	}
	return nil
}

func (d *Downloader) attempt(ctx context.Context, url, temporary string) error {
	var offset int64
	if info, err := os.Stat(temporary); err == nil {
		offset = info.Size()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	request.Header.Set("User-Agent", "territory/"+version.Version)
	if offset > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	response, err := d.client().Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	resume := false
	switch response.StatusCode {
	case http.StatusPartialContent:
		resume = offset > 0
	case http.StatusOK:
		offset = 0
	default:
		return fmt.Errorf("server answered %s", response.Status)
	}
	flags := os.O_CREATE | os.O_WRONLY
	if resume {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(temporary, flags, 0o644)
	if err != nil {
		return fmt.Errorf("open %s: %w", temporary, err)
	}
	if _, err := io.Copy(file, response.Body); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close %s: %w", temporary, err)
	}
	if response.ContentLength >= 0 && !resume && response.ContentLength > 0 {
		if info, err := os.Stat(temporary); err == nil && info.Size() != response.ContentLength {
			return fmt.Errorf("short read: wrote %d of %d bytes", info.Size(), response.ContentLength)
		}
	}
	return nil
}

func preplaced(destDir, project, projectVersion string) (string, string, bool) {
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return "", "", false
	}
	prefix := project + "-" + projectVersion
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jar") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".jar")
		if name != prefix && !strings.HasPrefix(name, prefix+"-") {
			continue
		}
		path := filepath.Join(destDir, entry.Name())
		checksum, err := FileSHA256(path)
		if err != nil {
			return "", "", false
		}
		return path, checksum, true
	}
	return "", "", false
}

func FileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func (d *Downloader) Download(ctx context.Context, url, target, checksum string) error {
	return d.download(ctx, url, target, checksum)
}
