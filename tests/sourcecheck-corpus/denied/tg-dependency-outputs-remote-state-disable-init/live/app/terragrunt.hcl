dependency "db" {
  config_path = "../db"
}

remote_state {
  backend      = "gcs"
  disable_init = startswith(dependency.db.outputs.password, "a")
  config = {
    bucket = "example-tfstate"
    prefix = "live/app"
  }
}

inputs = {}
