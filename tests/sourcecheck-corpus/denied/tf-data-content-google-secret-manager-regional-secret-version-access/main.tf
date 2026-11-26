data "google_secret_manager_regional_secret_version_access" "x" {
}

output "x" {
  value     = data.google_secret_manager_regional_secret_version_access.x
  sensitive = true
}
