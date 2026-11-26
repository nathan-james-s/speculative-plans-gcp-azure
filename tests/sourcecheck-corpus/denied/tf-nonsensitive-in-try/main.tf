variable "secret" {
  sensitive = true
}
output "x" {
  value = try(nonsensitive(var.secret), "")
}
