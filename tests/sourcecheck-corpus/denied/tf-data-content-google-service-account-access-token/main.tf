data "google_service_account_access_token" "x" {
}

output "x" {
  value     = data.google_service_account_access_token.x
  sensitive = true
}
