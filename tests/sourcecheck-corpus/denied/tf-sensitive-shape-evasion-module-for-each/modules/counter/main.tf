variable "s" {
  type = string
}

resource "random_id" "x" {
  count       = length(var.s)
  byte_length = 2
}
