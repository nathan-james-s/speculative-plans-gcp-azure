# A Terragrunt unit with no state yet, depending on live/network in the same
# workspace. It needs no stand-in outputs: its plan uses the network's real
# subnet_id, read from state.
dependency "network" {
  config_path = "../network"
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "specplan-sample-state", prefix = "payments-dev/api" }
}

inputs = {
  subnet_id = dependency.network.outputs.subnet_id
}
