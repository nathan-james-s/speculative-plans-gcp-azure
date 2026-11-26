variable "p" {}
output "x" {
  value = file(var.p)
}
