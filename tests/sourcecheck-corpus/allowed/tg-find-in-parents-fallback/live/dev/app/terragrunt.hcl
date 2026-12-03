include "root" {
  path = find_in_parent_folders("root.hcl", "root.hcl")
}

inputs = {
  name = "app"
}
