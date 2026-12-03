variable "names" {
  type    = list(string)
  default = ["a", "b"]
}

resource "random_id" "n" {
  count       = length(var.names)
  byte_length = 2
}
