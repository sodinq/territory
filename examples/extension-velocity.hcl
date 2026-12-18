# Example extension manifest: Velocity (the proxy that fronts member servers)
# as a runtime extension. The ProxyGroup controller writes a Workload with
# runtime "minecraft.velocity" and passes the backends through the allocation's
# minecraft.velocity extension config.
#
# Build installable packages with `just extension-packages`; the entrypoint is
# cmd/territory-runtime, which serves minecraft.velocity (or minecraft.paper /
# minecraft.vanilla) over the socket the host hands it.

extension "minecraft.velocity" {
  version    = "0.1.0"
  platform   = "agent"
  entrypoint = "velocity-extension"
  host_api   = "v1"

  capabilities = ["runtime.minecraft.velocity"]
  requires = [
    "filesystem.workload-dirs",
    "filesystem.artifact-cache",
  ]
}
