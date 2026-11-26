variable "name" {
  description = "Prefix for resource names. The units in examples/sample-estate/azure/live assume the default."
  type        = string
  default     = "specplan"
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,14}[a-z0-9]$", var.name))
    error_message = "name is 3-16 lowercase letters, digits, and hyphens."
  }
}

variable "subscription_id" {
  description = "The subscription the estate is in. Its names are derived from it (not drawn at random) so that they are known at plan time."
  type        = string
  validation {
    condition     = can(regex("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$", var.subscription_id))
    error_message = "subscription_id must be a subscription GUID."
  }
}

variable "location" {
  description = "Azure region."
  type        = string
}

variable "tags" {
  description = "Tags for every resource. app = specplan and purpose = sample-estate are always added."
  type        = map(string)
  default     = {}
}

variable "workspaces" {
  description = "Workspace names: the planned one (payments-dev/ prefix), another whose state it must never read (network-prod/ prefix), and, with conformance on, the reader whose read scope is the whole subscription (estate-reader/ prefix)."
  type = object({
    primary = optional(string, "payments-dev")
    other   = optional(string, "network-prod")
    reader  = optional(string, "estate-reader")
  })
  default = {}
  validation {
    condition     = length(distinct([var.workspaces.primary, var.workspaces.other, var.workspaces.reader])) == 3
    error_message = "workspaces: primary, other, and reader must be three different names."
  }
}

variable "developers" {
  description = "Principals (entra:<object id>) listed as developers of the primary workspace (payments-dev) in the workspaces output."
  type        = list(string)
  default     = []
}

variable "other_developers" {
  description = "Principals (entra:<object id>) listed as developers of the other workspace in the workspaces output."
  type        = list(string)
  default     = []
}

variable "generate_planted_secret" {
  description = "Generate the planted secret (random_password, output planted_secret). deploy/azure turns it off so that its state holds no secret value; whoever applies the units then picks the value."
  type        = bool
  default     = true
}

variable "apply_principals" {
  description = "Extra principals (object IDs) that may apply the estate's units, as the stand-in apply identity can: write its state and change the workload resource group. Typically the person trying the estate out."
  type        = list(string)
  default     = []
}

variable "log_daily_cap_gb" {
  description = "Daily ingestion cap of the estate's access-log workspace."
  type        = number
  default     = 0.5
}

variable "conformance" {
  description = "Also create what the conformance suite needs: a test token issuer (a public container holding only an OpenID discovery document and public keys, uploaded by the suite while it runs), test caller identities that trust it, and a third workspace in the workspaces output (workspaces.reader, estate-reader) whose read scope is the whole subscription, for the read-scope attacks. Off by default."
  type        = bool
  default     = false
}

variable "warm_runner" {
  description = "Turn on the warm runner of the primary workspace (payments-dev) in the workspaces output (workspaces.<name>.warm_runner in deploy/azure). Off by default: a warm runner has a fixed monthly cost (docs/cost.md). The conformance suite's warm runner tests run only when it is on."
  type        = bool
  default     = false
  nullable    = false
}
