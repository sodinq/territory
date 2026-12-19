extension "networking.proxy" {
  version    = "0.1.0"
  platform   = "control-plane"
  entrypoint = "proxy-controller"
  host_api   = "v1"

  capabilities = ["controller.proxygroup"]
  requires     = ["resources.read", "resources.write"]

  writes = ["Workload"]

  resource {
    group   = "networking.io.github.sodinq.territory"
    version = "v1"
    kind    = "ProxyGroup"
    plural  = "proxygroups"
    scope   = "Cluster"
  }

  resource {
    group   = "io.github.sodinq.territory"
    version = "v1"
    kind    = "Allocation"
    plural  = "allocations"
    scope   = "Cluster"
  }
}
