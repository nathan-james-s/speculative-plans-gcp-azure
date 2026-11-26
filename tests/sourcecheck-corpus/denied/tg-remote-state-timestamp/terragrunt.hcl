# Half the runs see one prefix at render and the other at init.
remote_state {
  backend  = "gcs"
  generate = { path = "backend.tf", if_exists = "overwrite_terragrunt" }
  config = {
    bucket = "example-state"
    prefix = tonumber(formatdate("s", timestamp())) % 2 == 0 ? "payments-dev/app" : "other-team/app"
  }
}
