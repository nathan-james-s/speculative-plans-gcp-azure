# Clean on its own: the caller passes it a secret.
variable "n" {
  type = number
}

resource "random_id" "x" {
  count       = var.n
  byte_length = 2
}
