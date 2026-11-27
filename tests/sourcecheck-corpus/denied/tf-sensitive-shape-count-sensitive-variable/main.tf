# The length of a sensitive variable (a workspace credential) as a number of instances.
variable "db_password" {
  type      = string
  sensitive = true
}

resource "random_id" "len" {
  count       = length(var.db_password)
  byte_length = 2
}
