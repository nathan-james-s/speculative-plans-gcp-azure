variable "secret" {
  sensitive = true
}
output "x" {
  value = <<-EOT
    leaked: ${nonsensitive(var.secret)}
  EOT
}
