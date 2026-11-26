variable "secret" {
  sensitive = true
  validation {
    condition     = nonsensitive(var.secret) != ""
    error_message = "x"
  }
}
