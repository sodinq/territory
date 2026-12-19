# Cluster configuration for territory.
#
#   sudo trctl init --control-plane --config cluster.hcl
#
# Every field is optional; the defaults below describe a single-machine
# development cluster. Production notes are inline.

cluster "prod" {
  api_version = "io.github.sodinq.territory/v1"

  control_plane {
    # Where clients and agents reach the API server. With HA (v0.3) this is
    # a load balancer address; the first entry is used for bootstrapping.
    endpoints = ["cp1:9443"]
    # Single-writer election for the scheduler and controllers (v0.3).
    leader_election = true
  }

  storage {
    # etcd is territory's only persistent store. One endpoint is a
    # single-node etcd (fine for dev and small clusters); three or five
    # endpoints give quorum and survive a member failure.
    etcd_endpoints = ["127.0.0.1:2379"]
    # embedded = true lets territory manage a single-node etcd itself.
    # Never enable this together with an external HA cluster.
    embedded = true
    data_dir = "/var/lib/territory/etcd"

    # Only the control plane connects to etcd. Use mTLS.
    # ca_cert = "/etc/territory/pki/etcd-ca.crt"
    # cert    = "/etc/territory/pki/etcd-client.crt"
    # key     = "/etc/territory/pki/etcd-client.key"
  }

  # Audit trail retention (T05). Every mutation writes an AuditRecord;
  # these are pruned once older than this window. "0s" keeps them forever.
  audit {
    retention = "168h"
  }

  server {
    listen = ":9443"

    # Serving certificate for the API server, and the CA that must have
    # signed client certificates (agents and trctl).
    tls_cert  = "/etc/territory/pki/server.crt"
    tls_key   = "/etc/territory/pki/server.key"
    client_ca = "/etc/territory/pki/ca.crt"

    read_header_timeout_seconds = 10

    # Per-identity API rate limit and a separate join bucket. Omit the
    # block to disable limiting.
    rate_limit {
      requests_per_second      = 50
      burst                    = 100
      join_requests_per_second = 2
      join_burst               = 5
    }
  }

  # Node defaults, applied by `trctl join` and by a bare territory-agent.
  agent {
    data_dir = "/var/lib/territory"
    labels   = { role = "game" }

    heartbeat_interval_seconds = 10
    lease_duration_seconds     = 40 # must be at least 3x the heartbeat
  }

  # Workload defaults. A workload may override any of these.
  defaults {
    java_version      = "21"
    minecraft_version = "1.21.11"
    memory            = "4Gi"
    cpu               = "2"
  }
}
