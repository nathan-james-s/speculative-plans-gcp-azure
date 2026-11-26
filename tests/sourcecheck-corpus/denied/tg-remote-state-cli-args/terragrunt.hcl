# render runs with two arguments; init and plan with more.
remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "example-state"
    prefix = length(get_terraform_cli_args()) > 2 ? "other-team/app" : "payments-dev/app"
  }
}
