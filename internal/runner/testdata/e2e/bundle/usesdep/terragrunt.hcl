# A dependency on a unit of another workspace, with mock outputs. The runner must
# plan with the mocks and never read the dependency's real outputs.
dependency "network" {
  config_path                             = "../other-ws/network"
  mock_outputs                            = { subnet_id = "mock-subnet" }
  mock_outputs_allowed_terraform_commands = ["validate", "plan"]
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite" }
  config   = { bucket = "example-state", prefix = "payments-dev/usesdep" }
}

inputs = { subnet_id = dependency.network.outputs.subnet_id }
