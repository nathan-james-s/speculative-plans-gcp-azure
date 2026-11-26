terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "other-team/app"
  }
}
