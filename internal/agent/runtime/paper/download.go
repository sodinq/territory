package paper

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
)

// PaperAPI is the PaperMC "Fill" v3 endpoint. v2 was retired: requests to
// api.papermc.io/v2 answer 410 Gone.
const DefaultPaperAPI = "https://fill.papermc.io/v3"

type downloader struct {
	apiURL string
	client *http.Client
}

// NewDownloader returns the PaperMC downloader against the public API.
func NewDownloader() Downloader {
	return &downloader{
		apiURL: DefaultPaperAPI,
		client: &http.Client{Timeout: 5 * time.Minute},
	}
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

// Fetch resolves the newest stable build for a Minecraft version and returns a
// cached jar path and its checksum. A jar already in destDir wins: an operator
// who pre-placed one is not overruled by a download.
func (d *downloader) Fetch(ctx context.Context, minecraftVersion, destDir string) (string, string, error) {
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return "", "", fmt.Errorf("paper: create artifact cache %s: %w", destDir, err)
	}
	if path, checksum, ok := preplaced(destDir, minecraftVersion); ok {
		return path, checksum, nil
	}

	builds, err := d.builds(ctx, minecraftVersion)
	if err != nil {
		return "", "", err
	}
	selected, ok := newestStable(builds)
	if !ok {
		return "", "", fmt.Errorf("paper: no downloadable server build for %s", minecraftVersion)
	}
	download, ok := selected.Downloads["server:default"]
	if !ok {
		return "", "", fmt.Errorf("paper: build %d of %s has no server download", selected.ID, minecraftVersion)
	}

	target := filepath.Join(destDir, download.Name)
	if info, err := os.Stat(target); err == nil && info.Size() == download.Size {
		if checksum, err := fileSHA256(target); err == nil && checksum == download.Checksums.SHA256 {
			return target, checksum, nil
		}
	}

	if err := d.download(ctx, download.URL, target, download.Checksums.SHA256); err != nil {
		return "", "", err
	}
	return target, download.Checksums.SHA256, nil
}

// builds lists the builds of one Minecraft version, newest first.
func (d *downloader) builds(ctx context.Context, minecraftVersion string) ([]build, error) {
	url := fmt.Sprintf("%s/projects/paper/versions/%s/builds", strings.TrimSuffix(d.apiURL, "/"), minecraftVersion)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("paper: list builds: %w", err)
	}
	request.Header.Set("User-Agent", "territory/"+Version)
	response, err := d.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("paper: list builds: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("paper: list builds for %s: %s", minecraftVersion, response.Status)
	}
	var builds []build
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&builds); err != nil {
		return nil, fmt.Errorf("paper: decode build list: %w", err)
	}
	return builds, nil
}

// newestStable picks the first stable build; a version with only experimental
// builds still starts, with the newest of those.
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

// download streams to a temporary file, verifies the checksum, then renames.
func (d *downloader) download(ctx context.Context, url, target, checksum string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("paper: download %s: %w", url, err)
	}
	request.Header.Set("User-Agent", "territory/"+Version)
	response, err := d.client.Do(request)
	if err != nil {
		return fmt.Errorf("paper: download %s: %w", url, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("paper: download %s: %s", url, response.Status)
	}

	temporary := target + ".part"
	file, err := os.Create(temporary)
	if err != nil {
		return fmt.Errorf("paper: create %s: %w", temporary, err)
	}
	digest := sha256.New()
	if _, err := io.Copy(io.MultiWriter(file, digest), response.Body); err != nil {
		_ = file.Close()
		_ = os.Remove(temporary)
		return fmt.Errorf("paper: download %s: %w", url, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("paper: close %s: %w", temporary, err)
	}
	if checksum != "" {
		if got := hex.EncodeToString(digest.Sum(nil)); got != checksum {
			_ = os.Remove(temporary)
			return fmt.Errorf("paper: checksum mismatch for %s: got %s, want %s", url, got, checksum)
		}
	}
	if err := os.Rename(temporary, target); err != nil {
		return fmt.Errorf("paper: move %s into place: %w", target, err)
	}
	return nil
}

// preplaced looks for a jar an operator already put in the cache, matching
// paper-<version>-<build>.jar or paper-<version>.jar.
func preplaced(destDir, minecraftVersion string) (string, string, bool) {
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return "", "", false
	}
	prefix := "paper-" + minecraftVersion
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jar") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".jar")
		if name != prefix && !strings.HasPrefix(name, prefix+"-") {
			continue
		}
		path := filepath.Join(destDir, entry.Name())
		checksum, err := fileSHA256(path)
		if err != nil {
			return "", "", false
		}
		return path, checksum, true
	}
	return "", "", false
}

func fileSHA256(path string) (string, error) {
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
