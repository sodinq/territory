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
  plugin {
    path   = "LuckPerms.jar"
    url    = "https://example.invalid/LuckPerms-5.4.0.jar"
    sha256 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
  }
}
