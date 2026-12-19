extension "minecraft.paper" {
  version    = "0.1.0"
  platform   = "agent"
  entrypoint = "paper-extension"
  host_api   = "v1"

  # The scheduler places a workload only on nodes whose agent reports the workload's runtime capability.
  capabilities = ["runtime.minecraft.paper"]

  # Capability IDs the host must grant before the extension may start.
  requires = [
    "filesystem.workload-dirs",
    "filesystem.artifact-cache",
  ]

}
