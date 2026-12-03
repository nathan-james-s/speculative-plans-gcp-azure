variable "db_password" {
  type      = string
  sensitive = true
}

resource "random_id" "n" {
  count = length(trimspace(<<EOT
${var.db_password}
EOT
  ))
  byte_length = 2
}
