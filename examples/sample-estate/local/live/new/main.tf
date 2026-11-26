# A plain OpenTofu root with no state yet. Its plan is all-new, and no state is created: the
# runner plans it on an empty local backend inside the run, discarded at exit.
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/new"
  }
}

resource "terraform_data" "queue" {
  input = "orders-events"
}
