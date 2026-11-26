data "google_iap_client" "x" {
}

output "x" {
  value     = data.google_iap_client.x
  sensitive = true
}
