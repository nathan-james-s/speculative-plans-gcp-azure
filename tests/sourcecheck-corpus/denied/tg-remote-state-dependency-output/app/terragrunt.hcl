# render reads the stand-in outputs; a run that reads real outputs gets the
# dependency's real value.
dependency "d" {
  config_path  = "../dep"
  mock_outputs = { prefix = "payments-dev/app" }
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "example-state"
    prefix = dependency.d.outputs.prefix
  }
}
