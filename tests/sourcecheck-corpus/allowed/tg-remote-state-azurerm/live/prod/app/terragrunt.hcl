include "root" {
  path = find_in_parent_folders("root.hcl")
}

terraform {
  source = "../../../modules//app"
}

inputs = {
  allowed_ips = ["203.0.113.0/24"]
}
