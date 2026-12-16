// Example: three replicas spread across nodes that carry region=cn.
// Apply with: trctl apply -f examples/workload-spread.hcl
workload "lobby" {
  runtime  = "paper"
  replicas = 3
  labels   = { tier = "lobby" }

  java {
    version = "21"
    memory  = "2Gi"
  }

  server {
    version = "1.21.11"
    port    = 25565
    eula    = true
    motd    = "territory lobby"

    properties = {
      view-distance = "6"
      max-players   = "50"
    }
  }

  resources {
    cpu    = "2"
    memory = "4Gi"
    disk   = "10Gi"
  }

  scheduling {
    selector = { region = "cn" }
    spread   = true
  }

  restart {
    policy            = "OnFailure"
    max_attempts      = 5
    backoff_seconds   = 5
  }

  network {
    port     = 25565
    protocol = "tcp"
  }
}
