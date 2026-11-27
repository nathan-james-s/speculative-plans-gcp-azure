dependency "db" {
  config_path = "${get_terragrunt_dir()}/../db"
}

inputs = {
  db_password = dependency.db.outputs.password
}
