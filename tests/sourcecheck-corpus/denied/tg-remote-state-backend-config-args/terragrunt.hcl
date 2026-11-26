# Without generate, Terragrunt passes remote_state's config to init as
# -backend-config arguments, worked out again for init: no generated file
# shows the other prefix.
remote_state {
  backend = "gcs"
  config = {
    bucket = "example-state"
    prefix = get_terraform_command() == "render" ? "payments-dev/app" : "other-team/app"
  }
}
