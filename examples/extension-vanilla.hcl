# Example extension manifest: the Vanilla runtime, shipped as an extension
# package so the node's built-in Paper runtime is not the only way to run a
# Minecraft server.
#
# Build installable packages with `just extension-packages`; the resulting
# directories under dist/extensions/ can be uploaded with
# `trctl extension install minecraft.vanilla --source dist/extensions/minecraft.vanilla/0.1.0`.
#
# The entrypoint is cmd/territory-runtime: it serves minecraft.vanilla (or
# minecraft.paper) over the socket the host hands it.

extension "minecraft.vanilla" {
  version    = "0.1.0"
  platform   = "agent"
  entrypoint = "vanilla-extension"
  host_api   = "v1"

  capabilities = ["runtime.minecraft.vanilla"]
  requires = [
    "filesystem.workload-dirs",
    "filesystem.artifact-cache",
  ]
}
