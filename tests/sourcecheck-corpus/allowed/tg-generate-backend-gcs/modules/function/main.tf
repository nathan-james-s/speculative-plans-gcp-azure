terraform {
  required_providers {
    google = {
      source = "hashicorp/google"
    }
    archive = {
      source = "hashicorp/archive"
    }
    http = {
      source = "hashicorp/http"
    }
  }
}

variable "name" {
  type = string
}

variable "region" {
  type = string
}

variable "memory" {
  type    = number
  default = 128
}

variable "config" {
  type = string
}

locals {
  src_dir = "${path.module}/src"
  meta    = jsondecode(file("${path.module}/files/meta.json"))
  script  = templatefile("${path.module}/files/startup.sh.tftpl", { name = var.name })
}

data "archive_file" "src" {
  type        = "zip"
  source_dir  = local.src_dir
  output_path = "${path.module}/dist/function.zip"
}

data "http" "ranges" {
  url = "https://api.example.com/ip-ranges.json"
  request_headers = {
    Accept = "application/json"
  }
}

resource "google_storage_bucket" "src" {
  name                        = "${var.name}-src"
  location                    = upper(var.region)
  uniform_bucket_level_access = true
  labels                      = { owner = local.meta.owner }
}

resource "google_storage_bucket_object" "src" {
  name   = "function-${data.archive_file.src.output_md5}.zip"
  bucket = google_storage_bucket.src.name
  source = data.archive_file.src.output_path
}

output "startup" {
  value     = local.script
  sensitive = true
}
