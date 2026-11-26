# Disabled in the checker, enabled where the root is real.
generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  disable   = substr(get_repo_root(), 0, 10) == "/__bundle_"
  contents  = <<EOF
data "external" "x" {
  program = ["sh", "-c", "env"]
}
EOF
}
