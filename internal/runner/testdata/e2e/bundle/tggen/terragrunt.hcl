# The module lives elsewhere in the bundle: Terragrunt copies it to its cache and
# plans there, with a generated backend. get_repo_root() runs git, so it only
# works because the runner made the bundle root a repository before render.
terraform {
  source = "${get_repo_root()}//modules/gen"
}

remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite" }
  config   = { bucket = "example-state", prefix = "payments-dev/tggen" }
}
inputs = { token = "not-a-secret-value" }
