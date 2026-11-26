data "google_storage_bucket_object_contents" "x" {
}

output "x" {
  value     = data.google_storage_bucket_object_contents.x
  sensitive = true
}
