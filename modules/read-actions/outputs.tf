output "refused" {
  description = "The actions the rule refuses, in input order. Empty means every action may be granted."
  value       = local.refused[var.host]
}

output "allowed" {
  description = "The actions the rule accepts, in input order."
  value       = [for a in var.actions : a if !contains(local.refused[var.host], a)]
}

output "message" {
  description = "What the rule accepts, for error messages."
  value = {
    azure = "Azure control-plane actions ending in /read, with no wildcards${length(local.rules.azure.list_actions) > 0 ? ", or one of ${join(", ", local.rules.azure.list_actions)}" : ""}. List actions such as listKeys, listAccountSas, listServiceSas, and config/list return credentials (a storage key can write state) and are never granted"
    gcp   = "GCP permissions whose verb is ${join(", ", local.rules.gcp.verbs)}, outside ${join(", ", local.rules.gcp.refused_prefixes)}. Permissions that write, run, sign, or mint tokens (getAccessToken, signBlob, secretmanager.versions.access, setMetadata, run.jobs.run, ...) are never granted"
  }[var.host]
}
