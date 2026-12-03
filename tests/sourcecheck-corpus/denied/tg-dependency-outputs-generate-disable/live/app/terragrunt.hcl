dependency "db" {
  config_path = "../db"
}

# Whether the file is generated shows whether the password starts with "a".
generate "bit" {
  path      = "bit.tf"
  if_exists = "overwrite"
  disable   = startswith(dependency.db.outputs.password, "a")
  contents  = "output \"bit\" {\n  value = true\n}\n"
}

inputs = {}
