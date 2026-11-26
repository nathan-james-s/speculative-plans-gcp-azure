locals {
  other = read_terragrunt_config(substr(get_repo_root(), 0, 10) == "/__bundle_" ? "common.hcl" : "/etc/terragrunt/common.hcl")
}
