include "root" {
  path   = find_in_parent_folders("root.hcl")
  expose = true
}

terraform {
  source = "${get_repo_root()}/modules//app"
}

inputs = {
  location = "eastus2"
  tags = {
    team = "platform"
    env  = include.root.locals.env
  }
}
