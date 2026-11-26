terraform {
  backend "gcs" {}
}

resource "terraform_data" "a" {
  input = "x"
}
