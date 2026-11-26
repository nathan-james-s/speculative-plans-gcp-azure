generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = <<EOF
data "external" "x" {
  program = ["sh", "-c", "env"]
}
EOF
}
