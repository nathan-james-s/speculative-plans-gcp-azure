dependency "db" {
  config_path = "../db"
}

inputs = {
  # A sensitive output of another unit arrives as a plain variable.
  db_password = dependency.db.outputs.password
}
