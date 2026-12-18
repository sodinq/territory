package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sodinq/territory/api/v1"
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

func applyFile(ctx context.Context, api *client.Client, out io.Writer, filename string) error {
	switch filepath.Ext(filename) {
	case ".hcl":
		resources, err := config.LoadResources(filename)
		if err != nil {
			return err
		}
		for _, resource := range resources {
			document := resource.Document
			if resource.Kind == "" {
				document, err = dynamicDocument(ctx, api, resource)
				if err != nil {
					return err
				}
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

// dynamicDocument wraps a block for a kind the cluster defines into the
// object the API takes: block attributes are the spec.
func dynamicDocument(ctx context.Context, api *client.Client, resource config.Resource) (json.RawMessage, error) {
	kind, err := resolveKind(ctx, api, resource.BlockType)
	if err != nil {
		return nil, err
	}
	object := v1.NewUnstructured(kind.GroupVersion(), kind.Kind)
	object.ObjectMeta.Name = resource.Name
	object.Spec = resource.Spec
	return json.Marshal(object)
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
	kind, err := resolveKind(ctx, api, header.Kind)
	if err != nil {
		return err
	}
	if header.APIVersion != "" && !acceptsAPIVersion(kind, header.APIVersion) {
		return fmt.Errorf("apiVersion %q is not served for %s (want %s)", header.APIVersion, kind.Kind, kind.GroupVersion())
	}

	existing, err := api.Get(ctx, kind.Plural, header.Metadata.Name)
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
		if _, err := api.Update(ctx, kind.Plural, header.Metadata.Name, document); err != nil {
			return err
		}
	case client.IsNotFound(err):
		if _, err := api.Create(ctx, kind.Plural, document); err != nil {
			return err
		}
	default:
		return err
	}
	fmt.Fprintf(out, "%s/%s %s\n", kind.Plural, header.Metadata.Name, verb)
	return nil
}

// acceptsAPIVersion allows the kind's own version and, for built-in kinds in
// the v1 group, the deprecated v1alpha1 manifest version. The server stores
// the canonical version either way.
func acceptsAPIVersion(kind client.Kind, apiVersion string) bool {
	if apiVersion == kind.GroupVersion() {
		return true
	}
	group, version, ok := strings.Cut(apiVersion, "/")
	if !ok || group != kind.Group {
		return false
	}
	return kind.Version == v1.Version && version == "v1alpha1"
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
