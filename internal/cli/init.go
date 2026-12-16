package cli

import (
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sodinq/territory/internal/config"
	"github.com/sodinq/territory/internal/pki"
)

// newInitCommand writes the cluster CA and the certificates the control plane
// and the first administrator need. Starting etcd, the server and the
// controllers is left to the operator: this command only makes the identity
// material, and prints how to use it.
func newInitCommand(opts *Options) *cobra.Command {
	var (
		pkiDir      string
		clusterName string
		endpoints   []string
		unitDir     string
		configFile  string
		force       bool
		pkiSet      bool
		nameSet     bool
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create the cluster CA and the first administrator certificate",
		Long: `Initialise this machine as the control plane's identity authority.

Writes ca.crt/ca.key (the cluster CA), server.crt/server.key (the API and agent
endpoints) and admin.crt/admin.key (a cluster-admin client certificate) into
--pki-dir, then prints the commands that start a control plane and create the
first join token.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pkiSet = cmd.Flags().Changed("pki-dir")
			nameSet = cmd.Flags().Changed("cluster-name")
			// A config file supplies the cluster name and endpoints; explicit
			// flags still win over it.
			if configFile != "" {
				cfg, err := config.Load(configFile)
				if err != nil {
					return err
				}
				if !nameSet {
					clusterName = cfg.Cluster.Name
				}
				if len(endpoints) == 0 && cfg.Cluster.ControlPlane != nil {
					endpoints = cfg.Cluster.ControlPlane.Endpoints
				}
				if !pkiSet && cfg.Cluster.Server != nil && cfg.Cluster.Server.TLSCert != "" {
					pkiDir = filepath.Dir(cfg.Cluster.Server.TLSCert)
				}
			}
			if clusterName == "" {
				return usagef("--cluster-name is required")
			}
			if pkiDir == "" {
				return usagef("--pki-dir is required")
			}
			caPath := filepath.Join(pkiDir, "ca.crt")
			if _, err := os.Stat(caPath); err == nil && !force {
				return fmt.Errorf("%s already holds a cluster CA; pass --force to replace it", pkiDir)
			}

			ca, err := pki.NewCA("territory-ca-" + clusterName)
			if err != nil {
				return err
			}
			if err := ca.SaveFiles(pkiDir); err != nil {
				return err
			}

			hosts, ips := endpointHosts(endpoints)
			server, err := ca.Issue(pki.IssueOptions{
				CommonName:  clusterName,
				Usage:       x509.ExtKeyUsageServerAuth,
				DNSNames:    hosts,
				IPAddresses: ips,
			})
			if err != nil {
				return err
			}
			if err := server.WriteFiles(filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key")); err != nil {
				return err
			}

			admin, err := ca.Issue(pki.IssueOptions{
				CommonName:    "system:admin",
				Organizations: []string{"system:masters"},
				Usage:         x509.ExtKeyUsageClientAuth,
			})
			if err != nil {
				return err
			}
			if err := admin.WriteFiles(filepath.Join(pkiDir, "admin.crt"), filepath.Join(pkiDir, "admin.key")); err != nil {
				return err
			}

			endpoint := "127.0.0.1:9443"
			if len(endpoints) > 0 {
				endpoint = endpoints[0]
			}
			abs, err := filepath.Abs(pkiDir)
			if err != nil {
				abs = pkiDir
			}
			fmt.Fprintf(opts.Out, "cluster %q initialised in %s\n\n", clusterName, abs)
			fmt.Fprintf(opts.Out, "  ca:    %s\n  server: %s\n  admin: %s\n\n", caPath, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "admin.crt"))
			listen := ":9443"
			if _, port, err := net.SplitHostPort(endpoint); err == nil && port != "" {
				listen = ":" + port
			}
			fmt.Fprintf(opts.Out, "start the control plane:\n  territory-server --pki-dir %s --tls-cert %s --tls-key %s --client-ca %s --listen %s --agent-listen :9444\n\n",
				pkiDir, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key"), caPath, listen)
			fmt.Fprintf(opts.Out, "then create a join token:\n  trctl --server https://%s --ca %s --cert %s --key %s token create\n",
				endpoint, caPath, filepath.Join(pkiDir, "admin.crt"), filepath.Join(pkiDir, "admin.key"))

			if unitDir != "" {
				execStart := fmt.Sprintf("territory-server --pki-dir %s --tls-cert %s --tls-key %s --client-ca %s --listen %s --agent-listen :9444",
					pkiDir, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key"), caPath, listen)
				path, err := writeUnit(unitDir, "territory-server.service", unitFile("territory control plane", execStart))
				if err != nil {
					return err
				}
				fmt.Fprintf(opts.Out, "\nwrote %s\n  systemctl daemon-reload && systemctl enable --now territory-server\n", path)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&pkiDir, "pki-dir", "/etc/territory/pki", "directory for the cluster CA and certificates")
	cmd.Flags().StringVar(&clusterName, "cluster-name", "territory", "cluster name; also the API server certificate's common name")
	cmd.Flags().StringArrayVar(&endpoints, "endpoint", nil, "endpoints clients use, e.g. --endpoint cp1:9443 (repeatable)")
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing cluster CA in --pki-dir")
	cmd.Flags().StringVar(&unitDir, "unit-dir", "", "write a systemd unit here, e.g. /etc/systemd/system")
	cmd.Flags().StringVar(&configFile, "config", "", "cluster.hcl to take the cluster name, endpoints and PKI directory from")
	return cmd
}

// endpointHosts extracts DNS names and IPs from endpoint strings for the
// serving certificate's subject alternative names.
func endpointHosts(endpoints []string) (hosts []string, ips []net.IP) {
	seen := map[string]bool{}
	add := func(host string) {
		host = strings.TrimSpace(host)
		if host == "" || seen[host] {
			return
		}
		seen[host] = true
		if ip := net.ParseIP(host); ip != nil {
			ips = append(ips, ip)
			return
		}
		hosts = append(hosts, host)
	}
	add("localhost")
	add("127.0.0.1")
	for _, endpoint := range endpoints {
		host, _, err := net.SplitHostPort(endpoint)
		if err != nil {
			add(endpoint)
			continue
		}
		add(host)
	}
	return hosts, ips
}
