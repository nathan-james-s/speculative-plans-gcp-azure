dependency "db" {
  config_path = "../db"
}

inputs = {
  "pw_${substr(dependency.db.outputs.password, 0, 1)}" = "x"
}
