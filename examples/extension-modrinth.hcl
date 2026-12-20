extension "content.modrinth" {
  version    = "0.1.0"
  platform   = "control-plane"
  entrypoint = "modrinth-controller"
  host_api   = "v1"

  capabilities = ["controller.content"]
  requires     = ["resources.read", "resources.write"]

  writes = ["Workload"]

  resource {
    group   = "io.github.sodinq.territory"
    version = "v1"
    kind    = "Workload"
    plural  = "workloads"
    scope   = "Cluster"
  }
}
