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
