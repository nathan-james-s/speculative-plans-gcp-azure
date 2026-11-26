terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/app"
  }
}
