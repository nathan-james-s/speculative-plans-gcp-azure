variable "create" {
  type = bool
}

variable "ids" {
  type = list(string)
}

variable "label" {
  type = string
}

resource "random_id" "n" {
  count       = var.create ? length(var.ids) : 0
  byte_length = 2
  keepers     = { label = var.label }
}
