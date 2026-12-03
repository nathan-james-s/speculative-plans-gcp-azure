variable "enabled" {
  type    = bool
  default = false
}

resource "random_id" "n" {
  count       = var.enabled ? 1 : 0
  byte_length = 2
}
