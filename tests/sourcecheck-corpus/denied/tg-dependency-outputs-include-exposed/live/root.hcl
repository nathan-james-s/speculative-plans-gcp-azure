dependency "db" {
  config_path = "../db"
}

inputs = {
  db_password = dependency.db.outputs.password
}
