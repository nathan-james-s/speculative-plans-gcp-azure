variable "settings" {}

resource "random_id" "len" {
  count       = length(var.settings)
  byte_length = 2
}
