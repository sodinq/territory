package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sodinq/territory/api/v1"
	"github.com/sodinq/territory/internal/bootstrap"
	"github.com/sodinq/territory/internal/client"
	"github.com/spf13/cobra"
)

func newTokenCommand(opts *Options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Manage node join tokens",
		Long: `A join token is shown once, when created; only its hash is stored, so
reading the BootstrapToken objects does not leak cluster credentials.`,
	}
	cmd.AddCommand(newTokenCreateCommand(opts), newTokenListCommand(opts), newTokenRevokeCommand(opts))
	return cmd
}

func newTokenCreateCommand(opts *Options) *cobra.Command {
	var (
		ttl      time.Duration
		nodeName string
		labels   []string
		usage    string
		roleName string
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a join token and print it once",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			plaintext, name, hash, err := bootstrap.New()
			if err != nil {
				return err
			}
			tokenLabels, err := parseKeyValues(labels)
			if err != nil {
				return err
			}
			token := &v1.BootstrapToken{}
			token.ObjectMeta.Name = name
			token.Spec.TokenHash = hash
			token.Spec.Usages = []v1.BootstrapTokenUsage{v1.BootstrapTokenUsage(usage)}
			token.Spec.NodeName = nodeName
			token.Spec.NodeLabels = tokenLabels
			if roleName != "" {
				if err := v1.ValidateRoleName(roleName); err != nil {
					return err
				}
				ctx, cancel := requestContext(cmd, opts)
				defer cancel()
				if _, err := api.Get(ctx, v1.KindRole, roleName); err != nil {
					if client.IsNotFound(err) {
						return fmt.Errorf("role %q does not exist; apply a Role manifest first", roleName)
					}
					return err
				}
				token.Spec.Role = roleName
			}
			if ttl > 0 {
				token.Spec.ExpiresAt = v1.NewTimestamp(time.Now().Add(ttl))
			}
			document, err := json.Marshal(token)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			if _, err := api.Create(ctx, v1.KindBootstrapToken, document); err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "%s\n", plaintext)
			fmt.Fprintf(opts.ErrOut, "token %s created", name)
			if ttl > 0 {
				fmt.Fprintf(opts.ErrOut, ", expires %s", time.Now().Add(ttl).UTC().Format(time.RFC3339))
			}
			if nodeName != "" {
				fmt.Fprintf(opts.ErrOut, ", bound to node %s", nodeName)
			}
			if roleName != "" {
				fmt.Fprintf(opts.ErrOut, ", binds role %s", roleName)
			}
			fmt.Fprintln(opts.ErrOut, "\nthis is the only time it is shown")
			return nil
		},
	}
	cmd.Flags().DurationVar(&ttl, "ttl", 24*time.Hour, "how long the token stays valid (0 = never expires)")
	cmd.Flags().StringVar(&nodeName, "node-name", "", "bind the token to one node identity")
	cmd.Flags().StringArrayVar(&labels, "labels", nil, "labels to stamp on the joining node, key=value")
	cmd.Flags().StringVar(&usage, "usage", string(v1.UsageJoinAgent), "token usage")
	cmd.Flags().StringVar(&roleName, "role", "", "custom Role to bind into the joining certificate (territory:role:<name>)")
	return cmd
}

func newTokenListCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List join tokens",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			list, err := api.List(ctx, v1.KindBootstrapToken, "")
			if err != nil {
				return err
			}
			if len(list.Items) == 0 {
				fmt.Fprintln(opts.Out, "No tokens found.")
				return nil
			}
			writer := tabwriter.NewWriter(opts.Out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(writer, "NAME\tUSES\tEXPIRES\tNODE\tREVOKED")
			for _, raw := range list.Items {
				token := &v1.BootstrapToken{}
				if err := json.Unmarshal(raw, token); err != nil {
					return err
				}
				expires := "never"
				if token.Spec.ExpiresAt != nil {
					expires = token.Spec.ExpiresAt.UTC().Format(time.RFC3339)
				}
				fmt.Fprintf(writer, "%s\t%d\t%s\t%s\t%t\n", token.Name, token.Status.Uses, expires, orDash(token.Spec.NodeName), token.Spec.Revoked)
			}
			return writer.Flush()
		},
	}
}

func newTokenRevokeCommand(opts *Options) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke <name>",
		Short: "Revoke a join token",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			api, err := clientFor(opts)
			if err != nil {
				return err
			}
			ctx, cancel := requestContext(cmd, opts)
			defer cancel()
			raw, err := api.Get(ctx, v1.KindBootstrapToken, args[0])
			if err != nil {
				return err
			}
			token := &v1.BootstrapToken{}
			if err := json.Unmarshal(raw, token); err != nil {
				return err
			}
			token.Spec.Revoked = true
			document, err := json.Marshal(token)
			if err != nil {
				return err
			}
			if _, err := api.Update(ctx, v1.KindBootstrapToken, args[0], document); err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "token %q revoked\n", args[0])
			return nil
		},
	}
}

func newJoinCommand(opts *Options) *cobra.Command {
	var (
		token     string
		dataDir   string
		nodeName  string
		labels    []string
		region    string
		zone      string
		address   string
		unitDir   string
		checkOnly bool
	)
	cmd := &cobra.Command{
		Use:   "join <control-plane-endpoint>",
		Short: "Join this machine to a cluster as a worker node",
		Long: `Redeem a join token for a client certificate and write it to
<data-dir>/pki. Starting the agent (and its service unit) is up to you for now;
the printed command is what to run.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if checkOnly {
				return reportChecks(opts.Out, joinChecks(cmd, opts, args[0], token, dataDir, nodeName, labels, address, unitDir))
			}
			if token == "" {
				return usagef("--token is required")
			}
			if dataDir == "" {
				return usagef("--data-dir is required")
			}
			nodeLabels, err := parseKeyValues(labels)
			if err != nil {
				return err
			}
			if address != "" {
				if err := v1.ValidateHostAddress(address); err != nil {
					return usagef("--address %q: %v", address, err)
				}
			}
			api, err := client.New(client.Config{
				Endpoint:   args[0],
				CACertFile: opts.CACert,
				Insecure:   opts.Insecure,
				Timeout:    opts.Timeout,
			})
			if err != nil {
				return err
			}
			response, err := api.Join(cmd.Context(), client.JoinRequest{
				Token:    token,
				NodeName: nodeName,
				Labels:   nodeLabels,
				Region:   region,
				Zone:     zone,
			})
			if err != nil {
				return err
			}
			paths, err := writeJoinCredentials(dataDir, response)
			if err != nil {
				return err
			}
			fmt.Fprintf(opts.Out, "node %q joined\n", response.NodeName)
			fmt.Fprintf(opts.Out, "  CA:   %s\n  cert: %s\n  key:  %s\n\n", paths.ca, paths.cert, paths.key)
			execStart := fmt.Sprintf("territory-agent --control-plane %s --cert %s --key %s --ca %s --data-dir %s --node-name %s",
				args[0], paths.cert, paths.key, paths.ca, dataDir, response.NodeName)
			if address != "" {
				execStart += " --address " + address
			}
			if unitDir != "" {
				path, err := writeUnit(unitDir, "territory-agent.service", unitFile("territory node agent", execStart))
				if err != nil {
					return err
				}
				fmt.Fprintf(opts.Out, "\nwrote %s\n  systemctl daemon-reload && systemctl enable --now territory-agent\n", path)
				return nil
			}
			fmt.Fprintf(opts.Out, "start the agent with:\n  %s\n", execStart)
			return nil
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "join token from `trctl token create`")
	cmd.Flags().StringVar(&dataDir, "data-dir", "", "node data directory (certificates go in <data-dir>/pki)")
	cmd.Flags().StringVar(&nodeName, "node-name", "", "node identity (default: hostname)")
	cmd.Flags().StringArrayVar(&labels, "labels", nil, "node labels, key=value")
	cmd.Flags().StringVar(&region, "region", "", "topology region")
	cmd.Flags().StringVar(&zone, "zone", "", "topology zone")
	cmd.Flags().StringVar(&address, "address", "", "advertised node address (IP or host) other nodes reach allocations on")
	cmd.Flags().StringVar(&unitDir, "unit-dir", "", "write a systemd unit here, e.g. /etc/systemd/system")
	cmd.Flags().BoolVar(&checkOnly, "check", false, "report preconditions and exit without redeeming the token")
	return cmd
}

func joinChecks(cmd *cobra.Command, opts *Options, endpoint, token, dataDir, nodeName string, labels []string, address, unitDir string) []check {
	var checks []check
	if token == "" {
		checks = append(checks, check{name: "join token", detail: "--token is required"})
	} else {
		id, secret, found := strings.Cut(token, ".")
		if !found || id == "" || secret == "" {
			checks = append(checks, check{name: "join token", detail: fmt.Sprintf("token %q does not look like an id.secret token from trctl token create", token)})
		} else {
			checks = append(checks, check{name: "join token", detail: "id.secret token given", ok: true})
		}
	}
	if dataDir == "" {
		checks = append(checks, check{name: "data directory", detail: "--data-dir is required"})
	} else {
		ok, detail := directoryCheck(dataDir)
		checks = append(checks, check{name: "data directory", detail: detail, ok: ok})
	}
	if nodeName != "" {
		if err := v1.ValidateName(nodeName); err != nil {
			checks = append(checks, check{name: "node name", detail: err.Error()})
		} else {
			checks = append(checks, check{name: "node name", detail: nodeName, ok: true})
		}
	}
	if _, err := parseKeyValues(labels); err != nil {
		checks = append(checks, check{name: "labels", detail: err.Error()})
	} else {
		checks = append(checks, check{name: "labels", detail: fmt.Sprintf("%d label(s)", len(labels)), ok: true})
	}
	if address != "" {
		if err := v1.ValidateHostAddress(address); err != nil {
			checks = append(checks, check{name: "address", detail: err.Error()})
		} else {
			checks = append(checks, check{name: "address", detail: address, ok: true})
		}
	}
	if unitDir != "" {
		ok, detail := directoryCheck(unitDir)
		checks = append(checks, check{name: "unit directory", detail: detail, ok: ok})
	}
	// The join endpoint needs no client certificate; only server verification.
	api, err := client.New(client.Config{
		Endpoint:   endpoint,
		CACertFile: opts.CACert,
		Insecure:   opts.Insecure,
		Timeout:    opts.Timeout,
	})
	if err != nil {
		checks = append(checks, check{name: "control plane", detail: err.Error()})
		return checks
	}
	ctx, cancel := requestContext(cmd, opts)
	defer cancel()
	if _, err := api.Version(ctx); err != nil {
		checks = append(checks, check{name: "control plane", detail: fmt.Sprintf("cannot reach %s: %v", endpoint, err)})
	} else {
		checks = append(checks, check{name: "control plane", detail: fmt.Sprintf("%s reachable", endpoint), ok: true})
	}
	return checks
}

type credentialPaths struct {
	ca   string
	cert string
	key  string
}

func writeJoinCredentials(dataDir string, response *client.JoinResponse) (credentialPaths, error) {
	dir := filepath.Join(dataDir, "pki")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return credentialPaths{}, err
	}
	paths := credentialPaths{
		ca:   filepath.Join(dir, "ca.crt"),
		cert: filepath.Join(dir, "agent.crt"),
		key:  filepath.Join(dir, "agent.key"),
	}
	files := []struct {
		path string
		data string
		mode os.FileMode
	}{
		{paths.ca, response.CACert, 0o644},
		{paths.cert, response.Certificate, 0o644},
		{paths.key, response.Key, 0o600},
	}
	for _, file := range files {
		if err := os.WriteFile(file.path, []byte(file.data), file.mode); err != nil {
			return credentialPaths{}, err
		}
	}
	return paths, nil
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func parseKeyValues(values []string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for _, value := range values {
		for pair := range strings.SplitSeq(value, ",") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			key, val, found := strings.Cut(pair, "=")
			if !found || key == "" {
				return nil, usagef("invalid label %q: want key=value", pair)
			}
			out[key] = val
		}
	}
	return out, nil
}
