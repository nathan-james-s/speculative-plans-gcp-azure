variable "secret" {
  sensitive = true
}
output "x" {
  value = core::nonsensitive(var.secret)
}
