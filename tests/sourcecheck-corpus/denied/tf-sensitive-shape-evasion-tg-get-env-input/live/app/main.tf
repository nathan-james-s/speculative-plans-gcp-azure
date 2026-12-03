variable "region" {
  type = string
}

resource "random_id" "len" {
  count       = length(var.region)
  byte_length = 2
}
