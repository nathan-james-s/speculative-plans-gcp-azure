# Providers baked into the runner image's filesystem mirror (research.md R9).
#
# Runners install providers only from this mirror: the platform CLI configuration
# excludes every direct download. A unit that needs a provider or version not
# listed here fails `init`. To add one, add it below and rebuild the image; keep
# the deployment's approved catalog (`catalog.providers`) in step with this file.
#
# The image build copies this file to providers.tf and runs
# `tofu providers mirror` on it. Versions are exact so a rebuild is reproducible.

terraform {
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "5.14.0"
    }
    azuread = {
      source  = "hashicorp/azuread"
      version = "3.10.0"
    }
    google = {
      source  = "hashicorp/google"
      version = "8.12.0"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.9.1"
    }
    null = {
      source  = "hashicorp/null"
      version = "3.3.2"
    }
    time = {
      source  = "hashicorp/time"
      version = "0.14.2"
    }
    http = {
      source  = "hashicorp/http"
      version = "3.6.3"
    }
  }
}
