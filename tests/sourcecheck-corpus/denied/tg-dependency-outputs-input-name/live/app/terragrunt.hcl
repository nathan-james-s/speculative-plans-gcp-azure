dependency "db" {
  config_path = "../db"
}

inputs = {
  # Which variable is set shows a bit of the password.
  (startswith(dependency.db.outputs.password, "a") ? "db_password" : "other") = "x"
}
