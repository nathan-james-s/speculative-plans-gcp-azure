data "google_runtimeconfig_variable" "x" {
}

output "x" {
  value     = data.google_runtimeconfig_variable.x
  sensitive = true
}
