# Values read from files that read no dependency outputs may go anywhere.
include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}

dependency "db" {
  config_path = "../db"
}

prevent_destroy = include.root.locals.env.locals.keep

inputs = {
  env         = include.root.locals.env.locals.name
  db_password = dependency.db.outputs.password
}
