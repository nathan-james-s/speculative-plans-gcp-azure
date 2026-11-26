remote_state {
  backend = "gcs"
  config  = { bucket = "example-state", prefix = "smoke/app" }
}
inputs = { length = 20 }
