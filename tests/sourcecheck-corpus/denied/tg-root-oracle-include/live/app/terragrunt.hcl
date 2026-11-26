include "root" {
  path = substr(get_repo_root(), 0, 10) == "/__bundle_" ? find_in_parent_folders("root.hcl") : "/etc/terragrunt/root.hcl"
}
