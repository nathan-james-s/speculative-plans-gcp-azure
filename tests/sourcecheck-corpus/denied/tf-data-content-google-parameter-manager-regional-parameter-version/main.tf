data "google_parameter_manager_regional_parameter_version" "x" {
}

output "x" {
  value     = data.google_parameter_manager_regional_parameter_version.x
  sensitive = true
}
