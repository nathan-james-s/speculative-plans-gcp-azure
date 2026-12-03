include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}

prevent_destroy = startswith(include.root.inputs.db_password, "a")
