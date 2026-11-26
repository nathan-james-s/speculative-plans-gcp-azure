data "google_secret_manager_regional_secret_version" "x" {
}

output "x" {
  value     = data.google_secret_manager_regional_secret_version.x
  sensitive = true
}
