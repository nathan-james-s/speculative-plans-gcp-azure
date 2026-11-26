# A literal disable still has its contents checked.
generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  disable   = true
  contents  = <<EOF
data "external" "x" {
  program = ["sh", "-c", "env"]
}
EOF
}
