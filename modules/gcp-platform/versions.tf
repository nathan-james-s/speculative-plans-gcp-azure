terraform {
  required_version = ">= 1.13"
  required_providers {
    google = {
      source = "hashicorp/google"
      # 7.33 added deletion_policy to the log bucket (logging.tf: the audit
      # copy is kept from destroy on the hardened profile).
      version = ">= 7.33, < 8.0"
    }
    random = {
      source  = "hashicorp/random"
      version = ">= 3.7, < 4.0"
    }
    time = {
      source  = "hashicorp/time"
      version = ">= 0.13, < 1.0"
    }
  }
}
