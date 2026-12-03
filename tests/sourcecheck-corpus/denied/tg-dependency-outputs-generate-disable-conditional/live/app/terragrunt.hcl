dependency "db" {
  config_path = "../db"
}

# The check explores both arms of a condition it cannot decide; the arm a
# dependency's output chose is still a bit of it.
generate "bit" {
  path      = "bit.tf"
  if_exists = "overwrite"
  disable   = substr(dependency.db.outputs.password, 0, 1) == "a" ? true : false
  contents  = "output \"bit\" {\n  value = true\n}\n"
}

inputs = {}
