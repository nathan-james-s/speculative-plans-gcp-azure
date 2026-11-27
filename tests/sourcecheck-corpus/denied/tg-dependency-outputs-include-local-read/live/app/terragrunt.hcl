include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}

terraform_version_constraint = include.root.locals.common.inputs.db_password

inputs = {}
