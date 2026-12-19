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
