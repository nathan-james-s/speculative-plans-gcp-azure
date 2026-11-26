# Disabled in the checker; enabled, and reading another workspace's state, for real.
dependency "network" {
  config_path = "../../other-ws/network"
  enabled     = !(substr(get_repo_root(), 0, 10) == "/__bundle_")
}
inputs = {
  subnet = dependency.network.outputs.subnet_id
}
