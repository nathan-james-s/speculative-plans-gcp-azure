# Providers mirrored only for the tests (`make provider-mirror`), never into the
# runner image: the image build copies providers.hcl alone, and the approved
# catalog never lists these.
#
# hashicorp/tfcoremock is HashiCorp's published mock provider for testing
# OpenTofu and Terraform themselves. Its resource types are declared in a
# dynamic_resources.json file in the working directory, and it reads and writes
# each resource as a JSON file on local disk, so an import of one works with no
# account and no network. The generate test uses it to import a resource whose
# settable attribute is marked sensitive, which no other provider here can do
# offline. It must stay out of the image: a unit could make it read any JSON file
# the runner can read.
#
# To change a version, change it below, then refresh the pins as for
# providers.hcl (see the top of mirror.sh), with test-providers.hcl and
# test-providers.lock.hcl in place of providers.hcl and providers.lock.hcl.

terraform {
  required_providers {
    tfcoremock = {
      source  = "hashicorp/tfcoremock"
      version = "0.6.0"
    }
  }
}
