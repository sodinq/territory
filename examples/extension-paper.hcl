# Example extension manifest: an extension.hcl ships inside a versioned
# extension package directory, next to its executable.
#
#   paper-extension/
#   |-- extension.hcl
#   |-- paper-extension        <- executable named by `entrypoint`
#   `-- schemas/config.json
#
# The manifest is parsed by internal/extension (see `Manifest.Validate` for
# every rule enforced today).

extension "minecraft.paper" {
  version    = "0.1.0"
  platform   = "agent"
  entrypoint = "paper-extension"
  host_api   = "v1"

  # Capability IDs this extension provides. The scheduler places a workload
  # only on nodes whose agent reports the workload's runtime capability.
  capabilities = ["runtime.minecraft.paper"]

  # Capability IDs the host must grant before the extension may start.
  # A runtime extension needs its own workload directory and the shared
  # artifact cache, and nothing else.
  requires = [
    "filesystem.workload-dirs",
    "filesystem.artifact-cache",
  ]

  # Resource kinds this extension registers. A runtime extension registers
  # none; this block is here to document the shape for controller
  # extensions such as the ProxyGroup example in docs/architecture.md.
  #
  # resource {
  #   group   = "networking.io.github.sodinq.territory"
  #   version = "v1"
  #   kind    = "ProxyGroup"
  #   plural  = "proxygroups"
  #   scope   = "Cluster"
  # }
}
