variable "t" {}
output "x" {
  value = templatestring(var.t, {})
}
