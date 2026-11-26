data "google_kms_secret_asymmetric" "x" {
}

output "x" {
  value     = data.google_kms_secret_asymmetric.x
  sensitive = true
}
