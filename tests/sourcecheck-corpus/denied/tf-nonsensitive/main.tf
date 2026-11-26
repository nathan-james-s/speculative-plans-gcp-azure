variable "secret" {
  sensitive = true
}
output "x" {
  value = nonsensitive(var.secret)
}
