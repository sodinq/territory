cluster "prod" {
  api_version = "io.github.sodinq.territory/v1"

  control_plane {
    endpoints = ["cp1:9443"]
    leader_election = true
  }

  storage {
    # etcd is territory's only persistent store.
    etcd_endpoints = ["127.0.0.1:2379"]
    # Never enable this together with an external HA cluster.
    embedded = true
    data_dir = "/var/lib/territory/etcd"

    # Only the control plane connects to etcd.
  }

  audit {
    retention = "168h"
  }

  worlds {
    dir  = "/var/lib/territory/worlds"
    keep = 3
  }

  server {
    listen = ":9443"

    tls_cert  = "/etc/territory/pki/server.crt"
    tls_key   = "/etc/territory/pki/server.key"
    client_ca = "/etc/territory/pki/ca.crt"

    read_header_timeout_seconds = 10

    rate_limit {
      requests_per_second      = 50
      burst                    = 100
      join_requests_per_second = 2
      join_burst               = 5
    }
  }

  agent {
    data_dir = "/var/lib/territory"
    labels   = { role = "game" }
    # Empty detects a non-loopback interface; 127.0.0.1 only for single-host clusters.

    heartbeat_interval_seconds = 10
    lease_duration_seconds     = 40 # must be at least 3x the heartbeat
  }

  defaults {
    java_version      = "21"
    minecraft_version = "1.21.11"
    memory            = "4Gi"
    cpu               = "2"
  }
}
