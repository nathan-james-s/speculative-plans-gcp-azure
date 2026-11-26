# The command, the time, and the environment may shape anything but where state
# is: here an input and a generated file without a backend. The backend's key
# comes from a path function, which is the same for every command.
locals {
  command = get_terraform_command()
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "example-state"
    prefix = "payments-dev/${path_relative_to_include()}"
  }
}

generate "note" {
  path      = "note.tf"
  if_exists = "overwrite"
  contents  = local.command == "plan" ? "locals {\n  planned = true\n}\n" : "locals {\n  planned = false\n}\n"
}

inputs = {
  command = local.command
  region  = get_env("DEPLOY_REGION", "europe-west1")
}
