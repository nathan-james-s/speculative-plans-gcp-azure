dependency "db" {
  config_path = "../db"
}

# Names computed from the values: the check can't tell which variable gets what.
inputs = { for k, v in dependency.db.outputs : "${k}_${substr(v, 0, 1)}" => v }
