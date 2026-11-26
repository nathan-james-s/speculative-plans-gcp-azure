data "google_secret_manager_secret_version" "x" {
}

output "x" {
  value     = data.google_secret_manager_secret_version.x
  sensitive = true
}
