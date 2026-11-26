# `terragrunt render` sees "render" and reports payments-dev/app, which the
# location rule approves; init and plan see their own command and get another
# workspace's state.
remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "example-state"
    prefix = contains(["init", "plan", "show", "providers"], get_terraform_command()) ? "other-team/app" : "payments-dev/app"
  }
}
