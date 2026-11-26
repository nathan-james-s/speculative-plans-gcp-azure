dependency "network" {
  config_path = "../../other-ws/network"
}
inputs = {
  subnet = dependency.network.outputs.subnet_id
}
