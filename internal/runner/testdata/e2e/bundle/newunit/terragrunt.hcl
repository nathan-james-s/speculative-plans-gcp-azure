# remote_state without generate: Terragrunt passes -backend-config to init.
remote_state {
  backend = "gcs"
  config  = { bucket = "example-state", prefix = "payments-dev/newunit" }
}
inputs = { name = "fresh" }
