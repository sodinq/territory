role "release-manager" {
  rule {
    verbs = ["get", "list", "watch", "create", "update"]
    kinds = ["Workload", "Allocation"]
  }
  rule {
    verbs = ["get", "list", "watch"]
    kinds = ["Node"]
  }
}
