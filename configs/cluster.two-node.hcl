# Two control-plane nodes sharing an external etcd cluster, plus the HA notes.
#
#   sudo trctl join-control-plane  # v0.3; today pass this file to both servers
#
# The endpoints list is what clients and agents use; point them at a load
# balancer or list the control plane nodes directly.

cluster "prod" {
  api_version = "io.github.sodinq.territory/v1alpha1"

  control_plane {
    endpoints       = ["cp1:9443", "cp2:9443"]
    leader_election = true
  }

  storage {
    # External etcd, 3 members for quorum. Not embedded: territory does not
    # manage an HA etcd cluster in 0.1.
    etcd_endpoints = ["etcd1:2379", "etcd2:2379", "etcd3:2379"]
    embedded       = false
    ca_cert        = "/etc/territory/pki/etcd-ca.crt"
    cert           = "/etc/territory/pki/etcd-client.crt"
    key            = "/etc/territory/pki/etcd-client.key"
  }

  server {
    listen    = ":9443"
    tls_cert  = "/etc/territory/pki/server.crt"
    tls_key   = "/etc/territory/pki/server.key"
    client_ca = "/etc/territory/pki/ca.crt"

    read_header_timeout_seconds = 10
  }

  agent {
    data_dir                   = "/var/lib/territory"
    labels                     = { role = "game" }
    heartbeat_interval_seconds = 10
    lease_duration_seconds     = 40
  }

  defaults {
    java_version      = "21"
    minecraft_version = "1.21.11"
    memory            = "4Gi"
    cpu               = "2"
  }
}
