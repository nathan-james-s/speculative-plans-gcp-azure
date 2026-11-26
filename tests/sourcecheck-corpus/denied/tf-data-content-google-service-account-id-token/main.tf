data "google_service_account_id_token" "x" {
}

output "x" {
  value     = data.google_service_account_id_token.x
  sensitive = true
}
