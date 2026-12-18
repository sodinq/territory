# Example extension manifest for a controller extension that adds a resource
# kind: a ProxyGroup that fronts several workloads with a Velocity proxy.
#
#   extension "networking.proxy" {
#     ...
#   }
#
# It registers networking.io.github.sodinq.territory/v1 ProxyGroup. In 0.1 this parses and validates;
# the dynamic resource kind is served from 0.2 (see docs/roadmap).

extension "networking.proxy" {
  version    = "0.1.0"
  platform   = "control-plane"
  entrypoint = "proxy-controller"
  host_api   = "v1"

  capabilities = ["controller.proxygroup"]
  requires     = ["resources.read", "resources.write"]

  # Kinds the controller may write beyond the ones it registers below: a
  # ProxyGroup becomes one Workload.
  writes = ["Workload"]

  resource {
    group   = "networking.io.github.sodinq.territory"
    version = "v1"
    kind    = "ProxyGroup"
    plural  = "proxygroups"
    scope   = "Cluster"
  }
}
