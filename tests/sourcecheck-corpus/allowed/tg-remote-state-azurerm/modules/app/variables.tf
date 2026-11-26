variable "prefix" {
  type = string
}

variable "environment" {
  type = string
  validation {
    condition     = contains(["dev", "prod"], var.environment)
    error_message = "environment must be dev or prod"
  }
}

variable "location" {
  type    = string
  default = "eastus"
}

variable "tags" {
  type    = map(string)
  default = {}
}

variable "allowed_ips" {
  type    = list(string)
  default = null
}

variable "settings" {
  type = object({
    sku      = optional(string, "Standard")
    capacity = optional(number, 1)
  })
  default = {}
}

variable "db_password" {
  type      = string
  sensitive = true
  default   = null
}
