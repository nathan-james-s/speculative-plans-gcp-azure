variable "enabled" {
  type = bool
}

variable "names" {
  type = list(string)
}

variable "subnet_id" {
  type = string
}

resource "random_id" "n" {
  count       = var.enabled ? length(var.names) : 0
  byte_length = 2
  keepers     = { subnet = var.subnet_id }
}
