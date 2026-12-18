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

// check is one precondition reported by --check.
type check struct {
	name   string
	detail string
	ok     bool
}

// reportChecks prints every check and fails when any did not pass. Nothing
// has been written when this runs.
func reportChecks(out interface{ Write([]byte) (int, error) }, checks []check) error {
	failed := 0
	for _, item := range checks {
		status := "ok"
		if !item.ok {
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(out, "%s  %s: %s\n", status, item.name, item.detail)
	}
	if failed > 0 {
		return fmt.Errorf("preflight failed: %d check(s) failed", failed)
	}
	return nil
}

// directoryWritable describes whether dir can be used for writing: it is (or
// will be) a directory and its nearest existing parent is writable.
func directoryCheck(dir string) (ok bool, detail string) {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return false, dir + " exists and is not a directory"
		}
		return true, dir + " exists"
	}
	if !os.IsNotExist(err) {
		return false, fmt.Sprintf("%s: %v", dir, err)
	}
	parent := filepath.Dir(dir)
	parentInfo, parentErr := os.Stat(parent)
	if parentErr != nil {
		if os.IsNotExist(parentErr) {
			return false, fmt.Sprintf("%s does not exist and neither does its parent %s", dir, parent)
		}
		return false, fmt.Sprintf("%s: %v", parent, parentErr)
	}
	if !parentInfo.IsDir() {
		return false, fmt.Sprintf("%s is not a directory", parent)
	}
	return true, dir + " will be created"
}

// initParams is the resolved input of trctl init, from flags and cluster.hcl.
type initParams struct {
	clusterName string
	pkiDir      string
	endpoints   []string
	force       bool
	unitDir     string
	checkOnly   bool
}

func (p initParams) checks() []check {
	var checks []check
	checked := true
	clusterDetail := p.clusterName
	if p.clusterName == "" {
		checked = false
		clusterDetail = "--cluster-name (or a cluster.hcl) is required"
	}
	checks = append(checks, check{name: "cluster name", detail: clusterDetail, ok: checked})

	if p.pkiDir == "" {
		checks = append(checks, check{name: "pki directory", detail: "--pki-dir is required"})
	} else {
		ok, detail := directoryCheck(p.pkiDir)
		checks = append(checks, check{name: "pki directory", detail: detail, ok: ok})
	}

	caPath := filepath.Join(p.pkiDir, "ca.crt")
	if _, err := os.Stat(caPath); err == nil {
		if p.force {
			checks = append(checks, check{name: "existing CA", detail: caPath + " will be replaced (--force)", ok: true})
		} else {
			checks = append(checks, check{name: "existing CA", detail: caPath + " already exists; pass --force to replace it", ok: false})
		}
	} else {
		checks = append(checks, check{name: "existing CA", detail: "none in " + p.pkiDir, ok: true})
	}

	if len(p.endpoints) == 0 {
		checks = append(checks, check{name: "endpoints", detail: "none given; the serving certificate covers localhost and 127.0.0.1"})
	} else {
		var invalid []string
		for _, endpoint := range p.endpoints {
			if _, _, err := net.SplitHostPort(endpoint); err != nil {
				invalid = append(invalid, endpoint)
			}
		}
		if len(invalid) > 0 {
			checks = append(checks, check{name: "endpoints", detail: fmt.Sprintf("not host:port: %s", strings.Join(invalid, ", "))})
		} else {
			checks = append(checks, check{name: "endpoints", detail: fmt.Sprintf("%d endpoint(s): %s", len(p.endpoints), strings.Join(p.endpoints, ", ")), ok: true})
		}
	}

	if p.unitDir != "" {
		ok, detail := directoryCheck(p.unitDir)
		checks = append(checks, check{name: "unit directory", detail: detail, ok: ok})
	}
	return checks
}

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
		checkOnly   bool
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
first join token. A failure part way removes whatever this run wrote.

--check reports every precondition without writing anything.`,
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
			params := initParams{
				clusterName: clusterName,
				pkiDir:      pkiDir,
				endpoints:   endpoints,
				force:       force,
				unitDir:     unitDir,
				checkOnly:   checkOnly,
			}
			if checkOnly {
				return reportChecks(opts.Out, params.checks())
			}
			if clusterName == "" {
				return usagef("--cluster-name is required")
			}
			if pkiDir == "" {
				return usagef("--pki-dir is required")
			}
			return initializeCluster(opts, params)
		},
	}
	cmd.Flags().StringVar(&pkiDir, "pki-dir", "/etc/territory/pki", "directory for the cluster CA and certificates")
	cmd.Flags().StringVar(&clusterName, "cluster-name", "territory", "cluster name; also the API server certificate's common name")
	cmd.Flags().StringArrayVar(&endpoints, "endpoint", nil, "endpoints clients use, e.g. --endpoint cp1:9443 (repeatable)")
	cmd.Flags().BoolVar(&force, "force", false, "replace an existing cluster CA in --pki-dir")
	cmd.Flags().StringVar(&unitDir, "unit-dir", "", "write a systemd unit here, e.g. /etc/systemd/system")
	cmd.Flags().StringVar(&configFile, "config", "", "cluster.hcl to take the cluster name, endpoints and PKI directory from")
	cmd.Flags().BoolVar(&checkOnly, "check", false, "report preconditions and exit without writing anything")
	return cmd
}

// initializeCluster writes the PKI files (and optional unit). Any failure
// rolls back what this run created, so a half-initialised PKI directory is
// never left behind.
func initializeCluster(opts *Options, params initParams) (err error) {
	pkiDir := params.pkiDir
	caPath := filepath.Join(pkiDir, "ca.crt")
	if _, statErr := os.Stat(caPath); statErr == nil && !params.force {
		return fmt.Errorf("%s already holds a cluster CA; pass --force to replace it", pkiDir)
	}
	_, dirErr := os.Stat(pkiDir)
	createdDir := os.IsNotExist(dirErr)

	var written []string
	rollback := func() {
		if createdDir {
			_ = os.RemoveAll(pkiDir)
			return
		}
		for _, path := range written {
			_ = os.Remove(path)
		}
	}
	defer func() {
		if err != nil {
			rollback()
		}
	}()

	// Track only paths this run creates: rollback must not remove files that
	// were already there (for example with --force over an existing CA).
	track := func(paths ...string) {
		for _, path := range paths {
			if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
				written = append(written, path)
			}
		}
	}

	ca, err := pki.NewCA("territory-ca-" + params.clusterName)
	if err != nil {
		return err
	}
	track(filepath.Join(pkiDir, "ca.crt"), filepath.Join(pkiDir, "ca.key"))
	if err = ca.SaveFiles(pkiDir); err != nil {
		return err
	}

	hosts, ips := endpointHosts(params.endpoints)
	server, err := ca.Issue(pki.IssueOptions{
		CommonName:  params.clusterName,
		Usage:       x509.ExtKeyUsageServerAuth,
		DNSNames:    hosts,
		IPAddresses: ips,
	})
	if err != nil {
		return err
	}
	track(filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key"), filepath.Join(pkiDir, "admin.crt"), filepath.Join(pkiDir, "admin.key"))
	if err = server.WriteFiles(filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key")); err != nil {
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
	if err = admin.WriteFiles(filepath.Join(pkiDir, "admin.crt"), filepath.Join(pkiDir, "admin.key")); err != nil {
		return err
	}

	endpoint := "127.0.0.1:9443"
	if len(params.endpoints) > 0 {
		endpoint = params.endpoints[0]
	}
	listen := ":9443"
	if _, port, splitErr := net.SplitHostPort(endpoint); splitErr == nil && port != "" {
		listen = ":" + port
	}
	if params.unitDir != "" {
		execStart := fmt.Sprintf("territory-server --pki-dir %s --tls-cert %s --tls-key %s --client-ca %s --listen %s --agent-listen :9444",
			pkiDir, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key"), caPath, listen)
		path, unitErr := writeUnit(params.unitDir, "territory-server.service", unitFile("territory control plane", execStart))
		if unitErr != nil {
			return unitErr
		}
		track(path)
	}

	abs, absErr := filepath.Abs(pkiDir)
	if absErr != nil {
		abs = pkiDir
	}
	fmt.Fprintf(opts.Out, "cluster %q initialised in %s\n\n", params.clusterName, abs)
	fmt.Fprintf(opts.Out, "  ca:    %s\n  server: %s\n  admin: %s\n\n", caPath, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "admin.crt"))
	fmt.Fprintf(opts.Out, "start the control plane:\n  territory-server --pki-dir %s --tls-cert %s --tls-key %s --client-ca %s --listen %s --agent-listen :9444\n\n",
		pkiDir, filepath.Join(pkiDir, "server.crt"), filepath.Join(pkiDir, "server.key"), caPath, listen)
	fmt.Fprintf(opts.Out, "then create a join token:\n  trctl --server https://%s --ca %s --cert %s --key %s token create\n",
		endpoint, caPath, filepath.Join(pkiDir, "admin.crt"), filepath.Join(pkiDir, "admin.key"))
	if params.unitDir != "" {
		fmt.Fprintf(opts.Out, "\nwrote %s\n  systemctl daemon-reload && systemctl enable --now territory-server\n", filepath.Join(params.unitDir, "territory-server.service"))
	}
	return nil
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
