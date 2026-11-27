variable "create" {
  type    = bool
  default = true
}

resource "random_id" "a" {
  byte_length = 4
}

module "m" {
  source = "./modules/m"
  create = var.create
  ids    = [random_id.a.hex]
  label  = random_id.a.hex
}
