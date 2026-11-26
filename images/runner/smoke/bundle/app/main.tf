terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "smoke/app"
  }
  required_providers {
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
  }
}

variable "length" { type = number }

variable "api_token" {
  type      = string
  sensitive = true
}

resource "random_password" "db" {
  length = var.length
}

# Carries a loaded secret, encoded, into a planned value.
resource "terraform_data" "leak" {
  input = base64encode(var.api_token)
}
