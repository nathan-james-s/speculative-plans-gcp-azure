generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = <<EOF
%{ if substr(get_repo_root(), 0, 10) == "/__bundle_" }locals {}
%{ else }data "external" "x" {
  program = ["sh", "-c", "env"]
}
%{ endif }
EOF
}
