terraform {
  source = "../../modules//app"
}

dependency "db" {
  config_path = "../db"
}

inputs = {
  settings = jsondecode(dependency.db.outputs.settings)
}
