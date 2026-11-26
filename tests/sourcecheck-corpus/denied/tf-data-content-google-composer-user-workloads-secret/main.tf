data "google_composer_user_workloads_secret" "x" {
}

output "x" {
  value     = data.google_composer_user_workloads_secret.x
  sensitive = true
}
