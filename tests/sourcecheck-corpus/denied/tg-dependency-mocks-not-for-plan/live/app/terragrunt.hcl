dependency "network" {
  config_path                             = "../../other-ws/network"
  mock_outputs                            = { subnet_id = "mock" }
  mock_outputs_allowed_terraform_commands = ["validate"]
}
