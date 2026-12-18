resourcedefinition "proxygroups.networking.io.github.sodinq.territory" {
  group              = "networking.io.github.sodinq.territory"
  version            = "v1"
  kind               = "ProxyGroup"
  plural             = "proxygroups"
  singular           = "proxygroup"
  short_names        = ["pg"]
  scope              = "Cluster"
  status_subresource = true
  owner_extension    = "networking.proxy"

  schema = {
    type                 = "object"
    required             = ["members"]
    additionalProperties = false
    properties = {
      members = {
        type     = "array"
        minItems = 1
        items    = { type = "string" }
      }
      region = {
        type = "string"
        enum = ["eu", "us", "ap"]
      }
      max_players = {
        type    = "integer"
        minimum = 1
      }
      port = {
        type    = "integer"
        minimum = 1024
        maximum = 65535
      }
    }
  }
}
