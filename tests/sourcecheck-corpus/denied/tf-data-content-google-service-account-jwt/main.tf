data "google_service_account_jwt" "x" {
}

output "x" {
  value     = data.google_service_account_jwt.x
  sensitive = true
}
