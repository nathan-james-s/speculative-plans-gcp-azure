remote_state {
  backend = "gcs"
  config = {
    bucket = "b"
    prefix = "p"
  }
  encryption = {
    key_provider = "external"
  }
}
