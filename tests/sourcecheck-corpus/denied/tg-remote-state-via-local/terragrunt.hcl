# The command reaches the backend through two locals.
locals {
  command = get_terraform_command()
  prefix  = local.command == "render" ? "payments-dev/app" : "other-team/app"
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config   = { bucket = "example-state", prefix = local.prefix }
}
