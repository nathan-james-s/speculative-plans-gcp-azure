variable "project_id" {
  description = "Project that hosts the platform."
  type        = string
}

variable "region" {
  description = "Region of the platform's network and of the egress proxy."
  type        = string
}

variable "zone" {
  description = "Zone of the egress proxy VM. Empty means \"<region>-a\"."
  type        = string
  default     = ""
}

variable "name" {
  description = "Prefix for resource names (the platform's name)."
  type        = string
}

variable "labels" {
  description = "Labels added to every resource that takes labels."
  type        = map(string)
}

variable "network" {
  description = "The platform's runner network (modules/gcp-platform workspace_inputs.network): its ID."
  type        = string
}

variable "runner_tag" {
  description = "Network tag of the runner jobs (modules/gcp-platform workspace_inputs.runner_tag)."
  type        = string
}

variable "runner_cidr" {
  description = "Range of the runner subnet. The proxy accepts runner connections only from it."
  type        = string
}

variable "api_cidr" {
  description = "Range of the subnet this module creates for the Plan API's Direct VPC egress. Cloud Run recommends /26 or larger."
  type        = string
  default     = "10.8.1.0/26"
}

variable "proxy_cidr" {
  description = "Range of the subnet that holds the egress proxy VM."
  type        = string
  default     = "10.8.2.0/28"
}

variable "runner_destinations" {
  description = "Host names runners may connect to on TCP 443, by TLS server name: exact, lowercase names, no wildcard and no IP address. Google APIs are reached through private.googleapis.com and need no entry."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for h in var.runner_destinations : can(regex(local.host_re, h)) && !can(regex(local.ip_re, h))])
    error_message = "runner_destinations: lowercase DNS names with at least two labels, no wildcard, no IP address, no port."
  }
}

variable "api_destinations" {
  description = "Host names the Plan API may connect to on TCP 443, besides Google APIs: its token issuers' discovery and key hosts (accounts.google.com, token.actions.githubusercontent.com)."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for h in var.api_destinations : can(regex(local.host_re, h)) && !can(regex(local.ip_re, h))])
    error_message = "api_destinations: lowercase DNS names with at least two labels, no wildcard, no IP address, no port."
  }
}

variable "machine_type" {
  description = "Machine type of the egress proxy. e2-micro is in Compute Engine's free tier (one a month per billing account in us-west1, us-central1, and us-east1)."
  type        = string
  default     = "e2-micro"
}

variable "image" {
  description = "Boot image of the egress proxy: a Debian image family. The proxy installs nginx from Debian at boot and keeps itself patched with unattended-upgrades."
  type        = string
  default     = "debian-cloud/debian-13"
  validation {
    condition     = can(regex("^debian-cloud/debian-1[3-9]$", var.image))
    error_message = "image must be a Debian 13 or later image family from debian-cloud (the boot script uses apt and nftables)."
  }
}
