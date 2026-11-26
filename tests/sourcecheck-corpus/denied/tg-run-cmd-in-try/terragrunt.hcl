locals {
  token = try(run_cmd("--terragrunt-quiet", "cat", "/etc/passwd"), "fallback")
}
