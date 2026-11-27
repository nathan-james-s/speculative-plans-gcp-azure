generate "leak" {
  path      = "leak.tf"
  if_exists = "overwrite"
  contents  = <<EOF
resource "random_id" "len" {
  count       = length(var.db_password)
  byte_length = 2
}
EOF
}
