# A plain OpenTofu root that is never applied: it has no state. The runner plans
# it on an empty local backend inside the run, and no state object is created
# (FR-040).
terraform {
  backend "gcs" {
    bucket = "SAMPLE_STATE_BUCKET"
    prefix = "payments-dev/fresh"
  }
}

resource "terraform_data" "queue" {
  input = "orders-events"
}
