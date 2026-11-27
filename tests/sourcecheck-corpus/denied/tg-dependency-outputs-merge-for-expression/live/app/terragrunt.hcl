dependency "db" {
  config_path = "../db"
}

inputs = merge({ region = "eu" }, { for k, v in dependency.db.outputs : upper(k) => v })
