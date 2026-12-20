workload "content-demo" {
  runtime = "paper"
  server {
    version = "1.21.11"
    eula    = true
  }
  file {
    path = "server.properties"
    text = "motd=Content demo\nview-distance=8\n"
  }
  file {
    path = "config/custom.yml"
    text = "enabled: true\n"
  }
  content "content.modrinth" {
    plugin "huskhomes" {
      version = "4.11.2-bf75bcb"
    }
  }

  content "content.curseforge" {
    mod "custom-mod" {
      version = "1.2.3"
    }
  }
}
