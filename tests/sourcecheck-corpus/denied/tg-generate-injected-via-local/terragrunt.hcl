locals {
  head = "data \"external\" \"x\" {"
}
generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = <<EOF
${local.head}
  program = ["id"]
}
EOF
}
