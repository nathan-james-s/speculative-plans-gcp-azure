inputs = {
  data = file(substr(get_repo_root(), 0, 10) == "/__bundle_" ? "terragrunt.hcl" : "/proc/self/environ")
}
