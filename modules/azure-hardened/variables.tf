variable "name" {
  description = "Prefix for resource names (the root's name)."
  type        = string
}

variable "resource_group_name" {
  description = "The platform's resource group; the network and the proxy go in it."
  type        = string
}

variable "location" {
  description = "Azure region, the same as the platform's."
  type        = string
}

variable "tags" {
  description = "Tags for every resource, already including app and managed-by."
  type        = map(string)
}

variable "address_space" {
  description = "Address space of the virtual network: a /22 or larger. The first /23 is the Container Apps environment's subnet, the next /28 the proxy's."
  type        = string
  default     = "10.90.0.0/22"
  validation {
    condition = (can(cidrhost(var.address_space, 0)) && tonumber(split("/", var.address_space)[1]) <= 22 &&
    cidrhost(var.address_space, 0) == split("/", var.address_space)[0])
    error_message = "address_space must be a network address with a prefix of /22 or shorter, for example 10.90.0.0/22."
  }
  # Container Apps reserves these ranges for its own use (Azure documentation,
  # "Custom virtual networks"); an environment subnet inside one fails to deploy.
  validation {
    # Two ranges overlap when the shorter one's network, applied to the other's
    # start, is unchanged (cidrcontains is OpenTofu only).
    condition = !anytrue([for r in ["169.254.0.0/16", "172.30.0.0/16", "172.31.0.0/16", "192.0.2.0/24", "100.100.0.0/16"] :
      cidrhost("${cidrhost(var.address_space, 0)}/${min(tonumber(split("/", r)[1]), tonumber(split("/", var.address_space)[1]))}", 0) ==
      cidrhost("${cidrhost(r, 0)}/${min(tonumber(split("/", r)[1]), tonumber(split("/", var.address_space)[1]))}", 0)
    ])
    error_message = "address_space overlaps a range Container Apps reserves (169.254.0.0/16, 172.30.0.0/16, 172.31.0.0/16, 192.0.2.0/24, 100.100.0.0/16)."
  }
}

variable "allowed_names" {
  description = "Host names runners and the platform may reach on port 443, besides the platform's own (see main.tf). Exact, lowercase names (api.example.com) only: no wildcards, address literals, ports, or schemes."
  type        = list(string)
  default     = []
  validation {
    condition = alltrue([for n in var.allowed_names :
      length(n) <= 253 && can(regex("^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$", n))
    ])
    error_message = "allowed_names: exact, lowercase host names (api.example.com); no wildcards, IP addresses, ports, or schemes."
  }
}

variable "proxy_vm_size" {
  description = "Size of the proxy VM. The default, Standard_B2pts_v2 (2 Arm64 vCPUs, 1 GiB, burstable), was the cheapest size offered in the tested region; see docs/cost.md. Arm64 sizes (a p after the core count, as in B2pts_v2) get the Arm64 Ubuntu image."
  type        = string
  default     = "Standard_B2pts_v2"
  validation {
    condition     = can(regex("^Standard_[A-Za-z0-9_]+$", var.proxy_vm_size))
    error_message = "proxy_vm_size: an Azure VM size such as Standard_B2pts_v2."
  }
}

variable "proxy_boot_seconds" {
  description = "How long to wait after the proxy VM is created before the Container Apps environment may use the network: the VM installs and starts the proxy at first boot, and the environment needs it to pull its own images."
  type        = number
  default     = 180
}
