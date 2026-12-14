workload "survival" {
  runtime  = "paper"
  replicas = 1
  labels   = { tier = "game" }

  java {
    version = "21"
    memory  = "4Gi"
    flags   = ["-XX:+UseG1GC"]
  }

  server {
    version = "1.21.11"
    port    = 25565
    # Starting a server requires accepting the Minecraft EULA.
    eula    = true
    motd    = "territory survival"

    properties = {
      view-distance       = "10"
      simulation-distance = "8"
      max-players         = "20"
    }
  }

  # What one replica asks of its node.
  resources {
    cpu    = "4"
    memory = "8Gi"
    disk   = "20Gi"
  }

  scheduling {
    selector = { region = "cn" }
    spread   = true
  }

  restart {
    policy              = "Always"
    max_attempts        = 0 # 0 = retry forever
    backoff_seconds     = 5
    max_backoff_seconds = 300
  }

  network {
    port     = 25565
    protocol = "tcp"
  }

  extensions {
    luckperms = { version = "latest" }
  }

  shutdown_grace_seconds = 30
}
