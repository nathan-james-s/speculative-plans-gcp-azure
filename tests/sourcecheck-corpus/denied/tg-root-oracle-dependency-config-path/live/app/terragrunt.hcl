dependency "network" {
  config_path = substr(get_repo_root(), 0, 10) == "/__bundle_" ? "../db" : "../../other-ws/network"
}
