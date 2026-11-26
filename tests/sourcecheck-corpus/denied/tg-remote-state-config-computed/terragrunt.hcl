locals {
  cfg = { bucket = "b", prefix = "p", credentials = "x.json" }
}
remote_state {
  backend = "gcs"
  config  = local.cfg
}
