package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/client"
	"github.com/spf13/cobra"
)

func newGetCommand(opts *Options) *cobra.Command {
	var (
		selector   string
		involved   string
		auditUser  string
		auditSince string
		auditKind  string
	)
	cmd := &cobra.Command{
		Use:     "get <kind> [name]",
		Aliases: []string{"list"},
		Short:   "List resources, or print one resource as a table",
		Example: `  trctl get workloads
  trctl get workload survival
  trctl get allocations -l io.github.sodinq.territory/node=node-01
  trctl get nodes -o json
  trctl get audit --user ops-box --since 1h
  trctl get roles`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			info, err := resolveKind(ctx, api, args[0])
			if err != nil {
				return err
			}
			if len(args) == 2 {
				raw, err := api.Get(ctx, info.Plural, args[1])
				if err != nil {
					return err
				}
				return printSingle(opts.Out, info, raw, opts.Output)
			}
			if (auditUser != "" || auditSince != "" || auditKind != "") && info.Kind != v1.KindAuditRecord {
				return usagef("--user, --since and --kind only apply to `trctl get audit`")
			}
			query := url.Values{}
			if selector != "" {
				query.Set("labelSelector", selector)
			}
			if involved != "" {
				query.Set("involvedObject", involved)
			}
			if info.Kind == v1.KindAuditRecord {
				if auditUser != "" {
					query.Set("user", auditUser)
				}
				if auditSince != "" {
					query.Set("since", auditSince)
				}
				if auditKind != "" {
					query.Set("kind", auditKind)
				}
			}
			list, err := api.ListQuery(ctx, info.Plural, query)
			if err != nil {
				return err
			}
			return printList(opts.Out, info, list, opts.Output)
		},
	}
	cmd.Flags().StringVarP(&selector, "selector", "l", "", "label selector, e.g. io.github.sodinq.territory/node=node-01")
	cmd.Flags().StringVar(&involved, "for", "", "only events about this object, e.g. Workload/survival")
	cmd.Flags().StringVar(&auditUser, "user", "", "audit records by this user (only with `get audit`)")
	cmd.Flags().StringVar(&auditSince, "since", "", "audit records newer than this duration (1h) or RFC3339 time")
	cmd.Flags().StringVar(&auditKind, "kind", "", "audit records for this kind, e.g. Workload")
	return cmd
}

func newDescribeCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "describe <kind> <name>",
		Short: "Show a resource's metadata, spec and status in detail",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			info, err := resolveKind(ctx, api, args[0])
			if err != nil {
				return err
			}
			raw, err := api.Get(ctx, info.Plural, args[1])
			if err != nil {
				return err
			}
			obj, err := decodeObject(info, raw)
			if err != nil {
				return err
			}
			writeDescribe(opts.Out, info, obj)
			return nil
		},
	}
}

func newApplyCommand(opts *Options) *cobra.Command {
	var filenames []string
	cmd := &cobra.Command{
		Use:   "apply -f <file>",
		Short: "Create or update resources from JSON or YAML manifests",
		Long: `Create or update resources from manifests.

Manifests are JSON or YAML API objects with apiVersion, kind and
metadata.name. An existing object is updated only when its
metadata.resourceVersion still matches what is stored, so a stale file can
never silently revert a controller's change (the API server answers 409).

Workload manifests: see examples/workload-paper.yaml.
`,
		Example: `  trctl apply -f examples/workload-paper.yaml
  trctl apply -f a.yaml -f b.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(filenames) == 0 {
				return usagef("at least one manifest is required (-f <file>)")
			}
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			for _, filename := range filenames {
				if err := applyFile(ctx, api, opts.Out, filename); err != nil {
					return fmt.Errorf("%s: %w", filename, err)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVarP(&filenames, "filename", "f", nil, "manifest file (JSON or YAML)")
	return cmd
}

func newDeleteCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <kind> <name>",
		Short: "Delete a resource",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			info, err := resolveKind(ctx, api, args[0])
			if err != nil {
				return err
			}
			revision := int64(0)
			if raw, err := api.Get(ctx, info.Plural, args[1]); err == nil {
				if meta, err := decodeMeta(raw); err == nil {
					revision = meta.ResourceVersion
				}
			} else if client.IsNotFound(err) {
				return fmt.Errorf("%s %q not found", strings.ToLower(info.Kind), args[1])
			} else {
				return err
			}
			if err := api.Delete(ctx, info.Plural, args[1], revision); err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "%s %q deleted\n", strings.ToLower(info.Kind), args[1])
			return nil
		},
	}
}

func newVersionCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the client version, and the server's when reachable",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintf(opts.Out, "client: %s\n", versionLine())
			api, err := clientFor(opts)
			if err != nil {
				fmt.Fprintf(opts.ErrOut, "server: unreachable (%v)\n", err)
				return nil
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			raw, err := api.Version(ctx)
			if err != nil {
				fmt.Fprintf(opts.ErrOut, "server: unreachable (%v)\n", err)
				return nil
			}
			var server struct {
				GitVersion string `json:"gitVersion"`
				GitCommit  string `json:"gitCommit"`
				GoVersion  string `json:"goVersion"`
				Platform   string `json:"platform"`
			}
			if err := json.Unmarshal(raw, &server); err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "server: %s (commit %s, %s, %s)\n", server.GitVersion, server.GitCommit, server.GoVersion, server.Platform)
			return nil
		},
	}
}

func printSingle(out io.Writer, info client.Kind, raw json.RawMessage, format string) error {
	switch format {
	case "json":
		var pretty any
		if err := json.Unmarshal(raw, &pretty); err != nil {
			return err
		}
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(pretty)
	case "name":
		obj, err := decodeObject(info, raw)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s/%s\n", info.Plural, obj.GetObjectMeta().Name)
		return nil
	default:
		obj, err := decodeObject(info, raw)
		if err != nil {
			return err
		}
		return tableFor(out, info).Write([]v1.Object{obj})
	}
}

func printList(out io.Writer, info client.Kind, list *client.List, format string) error {
	objects := make([]v1.Object, 0, len(list.Items))
	for _, raw := range list.Items {
		obj, err := decodeObject(info, raw)
		if err != nil {
			return err
		}
		objects = append(objects, obj)
	}
	if info.Kind == v1.KindEvent || info.Kind == v1.KindAuditRecord {
		slices.SortStableFunc(objects, func(a, b v1.Object) int {
			return strings.Compare(eventTime(b), eventTime(a))
		})
	}
	switch format {
	case "json":
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(list)
	case "name":
		for _, obj := range objects {
			fmt.Fprintf(out, "%s/%s\n", info.Plural, obj.GetObjectMeta().Name)
		}
		return nil
	default:
		if len(objects) == 0 {
			fmt.Fprintf(out, "No %s found.\n", info.Plural)
			return nil
		}
		return tableFor(out, info).Write(objects)
	}
}

func writeDescribe(out io.Writer, info client.Kind, obj v1.Object) {
	meta := obj.GetObjectMeta()
	fmt.Fprintf(out, "Name:         %s\n", meta.Name)
	fmt.Fprintf(out, "Kind:         %s\n", info.Kind)
	if meta.UID != "" {
		fmt.Fprintf(out, "UID:          %s\n", meta.UID)
	}
	if meta.CreationTimestamp != nil {
		fmt.Fprintf(out, "Created:      %s (%s ago)\n", meta.CreationTimestamp.Format(time.RFC3339), humanAge(meta.CreationTimestamp.Time))
	}
	if meta.ResourceVersion != 0 {
		fmt.Fprintf(out, "Revision:     %d\n", meta.ResourceVersion)
	}
	if meta.Generation != 0 {
		fmt.Fprintf(out, "Generation:   %d\n", meta.Generation)
	}
	if meta.DeletionTimestamp != nil {
		fmt.Fprintf(out, "Deleting:     since %s\n", meta.DeletionTimestamp.Format(time.RFC3339))
	}
	if len(meta.Labels) > 0 {
		fmt.Fprintf(out, "Labels:       %s\n", joinLabels(meta.Labels))
	}
	if len(meta.OwnerReferences) > 0 {
		owners := make([]string, 0, len(meta.OwnerReferences))
		for _, owner := range meta.OwnerReferences {
			owners = append(owners, owner.Kind+"/"+owner.Name)
		}
		fmt.Fprintf(out, "Owned by:     %s\n", strings.Join(owners, ", "))
	}
	if conditions := conditionsOf(obj); len(conditions) > 0 {
		fmt.Fprintln(out, "Conditions:")
		for _, condition := range conditions {
			fmt.Fprintf(out, "  %s=%s reason=%s %s\n", condition.Type, condition.Status, condition.Reason, condition.Message)
		}
	}
	for _, field := range []struct {
		label string
		value any
	}{
		{"Spec", specOf(obj)},
		{"Status", statusOf(obj)},
	} {
		if field.value == nil {
			continue
		}
		rendered, err := json.MarshalIndent(field.value, "  ", "  ")
		if err != nil {
			continue
		}
		fmt.Fprintf(out, "\n%s:\n  %s\n", field.label, strings.TrimSpace(string(rendered)))
	}
}

type table interface {
	Write(objects []v1.Object) error
}

func tableFor(out io.Writer, info client.Kind) table {
	return &kindTable{out: out, info: info}
}

type kindTable struct {
	out  io.Writer
	info client.Kind
}

func (t *kindTable) Write(objects []v1.Object) error {
	w := tabwriter.NewWriter(t.out, 0, 4, 2, ' ', 0)
	headers := columns(t.info.Kind)
	fmt.Fprintln(w, strings.Join(headers, "\t"))
	for _, obj := range objects {
		fmt.Fprintln(w, strings.Join(row(t.info.Kind, obj), "\t"))
	}
	return w.Flush()
}

func columns(kind string) []string {
	switch kind {
	case v1.KindNode:
		return []string{"NAME", "STATUS", "AGENT", "CPU", "MEMORY", "AGE"}
	case v1.KindWorkload:
		return []string{"NAME", "PHASE", "READY", "RUNTIME", "VERSION", "AGE"}
	case v1.KindAllocation:
		return []string{"NAME", "WORKLOAD", "NODE", "PHASE", "ORDINAL", "PID", "AGE"}
	case v1.KindExtension:
		return []string{"NAME", "VERSION", "PLATFORM", "PHASE", "SIGNED", "AGE"}
	case v1.KindBootstrapToken:
		return []string{"NAME", "USES", "EXPIRES", "REVOKED", "AGE"}
	case v1.KindResourceDefinition:
		return []string{"NAME", "KIND", "GROUP", "SCOPE", "PHASE"}
	case v1.KindEvent:
		return []string{"LAST SEEN", "TYPE", "REASON", "OBJECT", "MESSAGE", "COUNT"}
	case v1.KindRole:
		return []string{"NAME", "RULES", "AGE"}
	case v1.KindAuditRecord:
		return []string{"TIME", "USER", "VERB", "KIND", "NAME", "OUTCOME", "CODE", "SOURCE"}
	case v1.KindWorldSnapshot:
		return []string{"NAME", "WORKLOAD", "ORDINAL", "SIZE", "FORMAT", "SOURCE", "REASON", "AGE"}
	default:
		return []string{"NAME", "AGE"}
	}
}

func row(kind string, obj v1.Object) []string {
	meta := obj.GetObjectMeta()
	age := "-"
	if meta.CreationTimestamp != nil {
		age = humanAge(meta.CreationTimestamp.Time)
	}
	switch typed := obj.(type) {
	case *v1.Node:
		return []string{
			typed.ObjectMeta.Name,
			statusOr(typed.Status.Phase),
			versionOr(typed.Status.Agent.Version),
			formatCPU(typed.Status.Allocated.CPUMillicores),
			formatMemory(typed.Status.Allocated.MemoryBytes),
			age,
		}
	case *v1.Workload:
		ready := fmt.Sprintf("%d/%d", typed.Status.ReadyReplicas, typed.Spec.Replicas)
		return []string{
			typed.ObjectMeta.Name,
			statusOr(typed.Status.Phase),
			ready,
			typed.Spec.Runtime,
			typed.Spec.Server.Version,
			age,
		}
	case *v1.Allocation:
		return []string{
			typed.ObjectMeta.Name,
			typed.Spec.WorkloadName,
			typed.Spec.NodeName,
			statusOr(typed.Status.Phase),
			fmt.Sprint(typed.Spec.Ordinal),
			zeroOr(typed.Status.PID),
			age,
		}
	case *v1.Extension:
		signed := "no"
		if typed.Spec.Signed {
			signed = "unverified"
			if typed.Spec.SignerKey != "" {
				signed = "yes"
			}
		}
		return []string{
			typed.ObjectMeta.Name,
			typed.Spec.Version,
			string(typed.Spec.Platform),
			statusOr(typed.Status.Phase),
			signed,
			age,
		}
	case *v1.BootstrapToken:
		expires := "never"
		if typed.Spec.ExpiresAt != nil {
			expires = humanAge(typed.Spec.ExpiresAt.Time)
		}
		return []string{
			typed.ObjectMeta.Name,
			fmt.Sprint(typed.Status.Uses),
			expires,
			fmt.Sprint(typed.Spec.Revoked),
			age,
		}
	case *v1.ResourceDefinition:
		return []string{
			typed.ObjectMeta.Name,
			typed.Spec.Kind,
			typed.Spec.Group,
			string(typed.Spec.Scope),
			statusOr(typed.Status.Phase),
		}
	case *v1.Event:
		seen := "-"
		if typed.LastTimestamp != nil {
			seen = humanAge(typed.LastTimestamp.Time)
		}
		return []string{
			seen,
			string(typed.Type),
			typed.Reason,
			typed.InvolvedObject.Kind + "/" + typed.InvolvedObject.Name,
			typed.Message,
			fmt.Sprint(typed.Count),
		}
	case *v1.Role:
		return []string{
			typed.ObjectMeta.Name,
			fmt.Sprintf("%d", len(typed.Spec.Rules)),
			age,
		}
	case *v1.WorldSnapshot:
		size := "-"
		if typed.Spec.SizeBytes > 0 {
			size = fmt.Sprintf("%dMiB", (typed.Spec.SizeBytes+1024*1024-1)/(1024*1024))
		}
		return []string{
			typed.ObjectMeta.Name,
			typed.Spec.WorkloadName,
			fmt.Sprint(typed.Spec.Ordinal),
			size,
			orDash(typed.Spec.Format),
			orDash(typed.Spec.SourceNode),
			orDash(typed.Spec.Reason),
			age,
		}
	case *v1.AuditRecord:
		when := "-"
		if !typed.Spec.Time.Time.IsZero() {
			when = typed.Spec.Time.UTC().Format(time.RFC3339)
		}
		return []string{
			when,
			typed.Spec.User,
			typed.Spec.Verb,
			typed.Spec.Kind,
			orDash(typed.Spec.Name),
			string(typed.Spec.Outcome),
			fmt.Sprint(typed.Spec.Code),
			orDash(typed.Spec.Source),
		}
	default:
		return []string{meta.Name, age}
	}
}

func eventTime(object v1.Object) string {
	switch typed := object.(type) {
	case *v1.Event:
		if typed.LastTimestamp == nil {
			return ""
		}
		return typed.LastTimestamp.UTC().Format("2006-01-02T15:04:05.000000000Z")
	case *v1.AuditRecord:
		return typed.Spec.Time.UTC().Format("2006-01-02T15:04:05.000000000Z")
	default:
		return ""
	}
}

func decodeObject(info client.Kind, raw json.RawMessage) (v1.Object, error) {
	obj := newObjectFor(info.Kind)
	if err := json.Unmarshal(raw, obj); err != nil {
		return nil, fmt.Errorf("decode %s: %w", info.Kind, err)
	}
	obj.GetTypeMeta().Kind = info.Kind
	return obj, nil
}

func newObjectFor(kind string) v1.Object {
	if info, err := v1.LookupKind(kind); err == nil {
		return info.NewObject()
	}
	return &v1.Unstructured{}
}

type metaEnvelope struct {
	Metadata v1.ObjectMeta `json:"metadata"`
}

func decodeMeta(raw json.RawMessage) (*v1.ObjectMeta, error) {
	var envelope metaEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	return &envelope.Metadata, nil
}

func resolveKind(ctx context.Context, api *client.Client, name string) (client.Kind, error) {
	kind, err := api.ResolveKind(ctx, name)
	if err == nil {
		return kind, nil
	}
	if !errors.Is(err, client.ErrUnknownKind) {
		return client.Kind{}, err
	}
	hint := ""
	if kinds, listErr := api.ListKinds(ctx); listErr == nil && len(kinds) > 0 {
		plurals := make([]string, 0, len(kinds))
		for _, kind := range kinds {
			plurals = append(plurals, kind.Plural)
		}
		hint = " (try one of: " + strings.Join(plurals, ", ") + ")"
	}
	return client.Kind{}, usagef("%v%s", err, hint)
}

func humanAge(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	elapsed := time.Since(t)
	switch {
	case elapsed < time.Minute:
		return fmt.Sprintf("%ds", int(elapsed.Seconds()))
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd", int(elapsed.Hours()/24))
	}
}

func joinLabels(labels map[string]string) string {
	keys := slices.Sorted(maps.Keys(labels))
	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, key+"="+labels[key])
	}
	return strings.Join(pairs, ",")
}

func statusOr(phase any) string {
	value := fmt.Sprint(phase)
	if value == "" {
		return "-"
	}
	return value
}

func versionOr(version string) string {
	if version == "" {
		return "-"
	}
	return version
}

func zeroOr(value int32) string {
	if value == 0 {
		return "-"
	}
	return fmt.Sprint(value)
}

func formatCPU(millicores int64) string {
	if millicores == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f", float64(millicores)/1000)
}

func formatMemory(bytes int64) string {
	if bytes == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1fGi", float64(bytes)/(1<<30))
}

func conditionsOf(obj v1.Object) []v1.Condition {
	switch typed := obj.(type) {
	case *v1.Node:
		return typed.Status.Conditions
	case *v1.Workload:
		return typed.Status.Conditions
	case *v1.Allocation:
		return typed.Status.Conditions
	case *v1.Extension:
		return typed.Status.Conditions
	case *v1.ResourceDefinition:
		return typed.Status.Conditions
	default:
		return nil
	}
}

func specOf(obj v1.Object) any {
	switch typed := obj.(type) {
	case *v1.Node:
		return typed.Spec
	case *v1.Workload:
		return typed.Spec
	case *v1.Allocation:
		return typed.Spec
	case *v1.Extension:
		return typed.Spec
	case *v1.BootstrapToken:
		return typed.Spec
	case *v1.ResourceDefinition:
		return typed.Spec
	case *v1.Unstructured:
		if len(typed.Spec) == 0 {
			return nil
		}
		return typed.Spec
	default:
		return nil
	}
}

func statusOf(obj v1.Object) any {
	switch typed := obj.(type) {
	case *v1.Node:
		return typed.Status
	case *v1.Workload:
		return typed.Status
	case *v1.Allocation:
		return typed.Status
	case *v1.Extension:
		return typed.Status
	case *v1.BootstrapToken:
		return typed.Status
	case *v1.ResourceDefinition:
		return typed.Status
	case *v1.Unstructured:
		if len(typed.Status) == 0 {
			return nil
		}
		return typed.Status
	default:
		return nil
	}
}
