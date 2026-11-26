# Replaces bundle/existing/main.tf in the test that assumes the source check
# missed something: nonsensitive() below is what the check denies.
#
# The test plants this unit's state, holding a planted secret, at the path of the
# in-run local backend the runner switches to, so the plan reads it without a cloud.
terraform {
  backend "gcs" {
    bucket = "example-state"
    prefix = "payments-dev/existing"
  }
}

variable "db_password" { sensitive = true }
variable "api_token" {
  type      = string
  sensitive = true
}

resource "terraform_data" "db" {
  input = { password = var.db_password, name = "db2" }
}

# Simulates a provider that copies a secret into an unmasked attribute.
resource "terraform_data" "api" {
  input = nonsensitive(urlencode(var.api_token))
}

# A literal secret only the gitleaks layer can know about. gitleaks:allow
resource "terraform_data" "app" {
  input = { client_secret = "q8Zr3xVt9LmPw2Ks7Hd4Yb", region = "westeurope" }
}

output "conn" {
  value     = "postgres://app:${var.db_password}@db2"
  sensitive = true
}
