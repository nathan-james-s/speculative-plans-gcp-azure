# Configuration generation for an existing resource (spec US8). `iac generate
# import-example` plans the import block below with configuration generation,
# read-only: nothing is imported and no state is created (this unit has none, so
# the runner plans it on an empty local backend inside the run). What comes back
# is the configuration for terraform_data.imported, with every comment removed
# and any sensitive or write-only attribute replaced by a variable reference.
#
# terraform_data is built into OpenTofu, so this needs no provider mirror and no
# cloud. It sits outside live/ because a plain `plan` of an import block with no
# configuration fails: only `generate` plans it.
terraform {
  backend "gcs" {
    bucket = "specplan-sample-state"
    prefix = "payments-dev/import-example"
  }
}

import {
  to = terraform_data.imported
  id = "existing-resource-1"
}
