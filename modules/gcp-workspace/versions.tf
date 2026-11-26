terraform {
  required_version = ">= 1.13"
  required_providers {
    google = {
      source = "hashicorp/google"
      # This module needs 7.18 (a fix for a worker pool's scaling mode, warm.tf);
      # every module and root declares the same floor, the highest any needs.
      version = ">= 7.33, < 8.0"
    }
    time = {
      source  = "hashicorp/time"
      version = ">= 0.13, < 1.0"
    }
  }
}
