# The unit with the planted secret. Its state (state/gcs/.../payments-dev/app/state.json in
# the dev harness) holds the planted secret: the database password under a
# sensitivity mask, and a base64 copy of it, unmasked, in a resource this
# configuration no longer declares. Neither may ever reach a caller.
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/app"
  }
}

# Loaded by the runner from the workspace's third-party credential mapping.
variable "db_password" {
  type      = string
  sensitive = true
}

variable "db_name" {
  type    = string
  default = "orders"
}

resource "terraform_data" "db" {
  input = {
    name     = var.db_name
    password = var.db_password
  }
}

output "conn" {
  value     = "postgres://app:${var.db_password}@${var.db_name}"
  sensitive = true
}
