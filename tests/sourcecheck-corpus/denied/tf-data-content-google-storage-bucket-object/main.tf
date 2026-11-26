data "google_storage_bucket_object" "x" {
}

output "x" {
  value     = data.google_storage_bucket_object.x
  sensitive = true
}
