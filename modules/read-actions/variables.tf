variable "host" {
  description = "Which cloud's rule applies: azure (role actions) or gcp (IAM permissions)."
  type        = string
  validation {
    condition     = contains(["azure", "gcp"], var.host)
    error_message = "host must be azure or gcp."
  }
}

variable "actions" {
  description = "The actions or permissions to check."
  type        = list(string)
  default     = []
}
