dependency "network" {
  config_path                            = "../../other-ws/network"
  mock_outputs                           = { subnet_id = "mock" }
  mock_outputs_merge_strategy_with_state = "shallow"
}
