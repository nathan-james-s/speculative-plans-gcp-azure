variable "names" {
  type    = list(string)
  default = ["a", "b"]
}

resource "random_id" "n" {
  for_each    = toset(var.names)
  byte_length = 2
}
