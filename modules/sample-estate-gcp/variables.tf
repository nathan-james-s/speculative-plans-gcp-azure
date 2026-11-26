variable "project_id" {
  description = "The project for the state bucket and the stand-in apply identity."
  type        = string
}

variable "region" {
  description = "Region of the state bucket."
  type        = string
}

variable "name" {
  description = "Prefix for resource names (the root's name): 3-15 characters."
  type        = string
  default     = "specplan"
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,13}[a-z0-9]$", var.name))
    error_message = "name must be 3-15 characters: a lowercase letter, then lowercase letters, digits, or hyphens."
  }
}

variable "labels" {
  description = "Labels for every resource that takes them."
  type        = map(string)
  default     = {}
}

variable "apply_impersonators" {
  description = "Members (for example \"serviceAccount:deployer@...\") allowed to act as the stand-in apply identity, to apply the sample units the way an adopter's CI/CD would."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for m in var.apply_impersonators : can(regex("^(user|serviceAccount|group):.+$", m))])
    error_message = "apply_impersonators must be IAM members of the form user:, serviceAccount:, or group:."
  }
}

variable "developers" {
  description = "Principals (google:<email>, lowercase) assigned as developers of both sample workspaces in the workspaces output."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for p in var.developers : can(regex("^google:[a-z0-9.@_/+-]+$", p))])
    error_message = "developers must be google:<email> in lowercase: the GCP host trusts no Entra issuer."
  }
}

variable "conformance" {
  description = "Create the conformance suite's three test callers (no role, no key; only apply_impersonators may act as them) and assign them in the workspaces output."
  type        = bool
  default     = false
}

variable "warm_runner" {
  description = "Turn the warm runner on for the primary workspace, payments-dev, in the workspaces output (deploy/gcp, sample_estate_warm_runner). network-prod never has one."
  type        = bool
  default     = false
}
