data "google_storage_object_signed_url" "x" {
}

output "x" {
  value     = data.google_storage_object_signed_url.x
  sensitive = true
}
