dependency "network" {
  config_path                             = "../../other-ws/network"
  mock_outputs                            = { subnet_id = "mock-subnet" }
  mock_outputs_allowed_terraform_commands = ["validate", "plan"]
}

dependency "db" {
  config_path = "../db"
}

dependency "dns" {
  config_path  = "../../other-ws/dns"
  skip_outputs = true
}

dependencies {
  paths = ["../db", "../../other-ws/dns"]
}

terraform {
  source = "../../modules//app"
}

remote_state {
  backend = "gcs"
  config = {
    bucket   = "example-tfstate"
    prefix   = "live/app"
    project  = "example-project"
    location = "us"
  }
}

inputs = {
  subnet_id = dependency.network.outputs.subnet_id
  db_host   = dependency.db.outputs.host
}
