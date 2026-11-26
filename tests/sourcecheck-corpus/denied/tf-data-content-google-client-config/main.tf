data "google_client_config" "x" {
}

output "x" {
  value     = data.google_client_config.x
  sensitive = true
}
