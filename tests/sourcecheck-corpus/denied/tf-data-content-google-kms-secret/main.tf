data "google_kms_secret" "x" {
}

output "x" {
  value     = data.google_kms_secret.x
  sensitive = true
}
