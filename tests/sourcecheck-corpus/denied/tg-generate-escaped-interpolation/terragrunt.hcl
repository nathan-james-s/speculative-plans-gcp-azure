generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = <<EOT
variable "secret" {
  sensitive = true
}
output "x" {
  value = "$${nonsensitive(var.secret)}"
}
EOT
}
