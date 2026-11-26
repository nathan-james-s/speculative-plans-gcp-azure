variable "src" {
  default = "./m"
}
module "x" {
  source = var.src
}
