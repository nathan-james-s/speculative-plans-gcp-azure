data "google_storage_bucket_object_content" "x" {
}

output "x" {
  value     = data.google_storage_bucket_object_content.x
  sensitive = true
}
