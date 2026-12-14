package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sodinq/territory/api/v1alpha1"
	"github.com/sodinq/territory/internal/client"
	"github.com/sodinq/territory/internal/config"
)

type manifestHeader struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string `json:"name"`
		ResourceVersion int64  `json:"resourceVersion"`
	} `json:"metadata"`
}

// applyFile applies every object in one manifest file.
//
// .hcl is the authoring format: workload blocks decode into Workload objects.
// .json is accepted because it is what the API speaks, which makes captured
// API responses replayable.
func applyFile(ctx context.Context, api *client.Client, out io.Writer, filename string) error {
	switch filepath.Ext(filename) {
	case ".hcl":
		workloads, err := config.LoadWorkloads(filename)
		if err != nil {
			return err
		}
		for _, workload := range workloads {
			document, err := json.Marshal(workload)
			if err != nil {
				return err
			}
			if err := applyDocument(ctx, api, out, document); err != nil {
				return err
			}
		}
		return nil
	case ".json":
		data, err := os.ReadFile(filename)
		if err != nil {
			return err
		}
		if !json.Valid(data) {
			return fmt.Errorf("%s: not valid JSON", filename)
		}
		return applyDocument(ctx, api, out, data)
	default:
		return fmt.Errorf("unsupported manifest type %q: apply reads .hcl and .json (see docs/reference/workload.md)", filepath.Ext(filename))
	}
}

func applyDocument(ctx context.Context, api *client.Client, out io.Writer, document json.RawMessage) error {
	var header manifestHeader
	if err := json.Unmarshal(document, &header); err != nil {
		return fmt.Errorf("decode manifest header: %w", err)
	}
	if header.Kind == "" {
		return errors.New("manifest has no kind")
	}
	if header.Metadata.Name == "" {
		return errors.New("manifest has no metadata.name")
	}
	info, err := v1alpha1.LookupKind(header.Kind)
	if err != nil {
		return err
	}
	if header.APIVersion != "" && header.APIVersion != v1alpha1.GroupVersion {
		return fmt.Errorf("apiVersion %q is not served by this cluster (want %s)", header.APIVersion, v1alpha1.GroupVersion)
	}

	existing, err := api.Get(ctx, info.Kind, header.Metadata.Name)
	verb := "created"
	switch {
	case err == nil:
		verb = "configured"
		if header.Metadata.ResourceVersion == 0 {
			// Adopt the stored revision so the update is an explicit
			// take-over, and still fails if the object changes between this
			// read and the write.
			existingMeta, err := decodeMeta(existing)
			if err != nil {
				return err
			}
			patched, err := withResourceVersion(document, existingMeta.ResourceVersion)
			if err != nil {
				return err
			}
			document = patched
		}
		if _, err := api.Update(ctx, info.Kind, header.Metadata.Name, document); err != nil {
			return err
		}
	case client.IsNotFound(err):
		if _, err := api.Create(ctx, info.Kind, document); err != nil {
			return err
		}
	default:
		return err
	}
	fmt.Fprintf(out, "%s/%s %s\n", info.Plural, header.Metadata.Name, verb)
	return nil
}

func withResourceVersion(document json.RawMessage, revision int64) (json.RawMessage, error) {
	var body map[string]any
	if err := json.Unmarshal(document, &body); err != nil {
		return nil, err
	}
	metadata, ok := body["metadata"].(map[string]any)
	if !ok {
		metadata = map[string]any{}
		body["metadata"] = metadata
	}
	metadata["resourceVersion"] = revision
	return json.Marshal(body)
}
