variable "db_password" {
  type      = string
  sensitive = true
}

resource "random_id" "n" {
  count       = length("%{for c in split("", var.db_password)}${c == "a" ? "x" : ""}%{endfor}")
  byte_length = 2
}
