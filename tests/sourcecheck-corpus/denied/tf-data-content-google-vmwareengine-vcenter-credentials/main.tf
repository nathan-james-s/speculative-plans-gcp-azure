data "google_vmwareengine_vcenter_credentials" "x" {
}

output "x" {
  value     = data.google_vmwareengine_vcenter_credentials.x
  sensitive = true
}
