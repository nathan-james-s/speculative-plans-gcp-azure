data "google_parameter_manager_regional_parameter_version_render" "x" {
}

output "x" {
  value     = data.google_parameter_manager_regional_parameter_version_render.x
  sensitive = true
}
