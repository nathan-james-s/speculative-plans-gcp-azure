data "google_vmwareengine_nsx_credentials" "x" {
}

output "x" {
  value     = data.google_vmwareengine_nsx_credentials.x
  sensitive = true
}
