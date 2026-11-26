package rules

import "sort"

// BackendAttributes lists, per supported backend type, the arguments a backend
// configuration may set. Everything that selects credentials, an identity, or an
// endpoint is left out: the platform supplies those, and a backend argument would
// take precedence over the platform's environment.
var BackendAttributes = map[string]map[string]bool{
	"azurerm": setOf("storage_account_name", "container_name", "key", "resource_group_name",
		"subscription_id", "use_azuread_auth"),
	"gcs": setOf("bucket", "prefix"),
}

// RemoteStateExtra lists arguments Terragrunt's remote_state accepts on top of
// BackendAttributes. Terragrunt uses them only to create a missing bucket, which the
// runner never asks it to do, and strips them before OpenTofu sees the backend.
var RemoteStateExtra = map[string]map[string]bool{
	"azurerm": setOf(),
	"gcs": setOf("project", "location", "skip_bucket_creation", "skip_bucket_versioning",
		"enable_bucket_policy_only", "gcs_bucket_labels"),
}

func backendAttrList(typ string) []string {
	var out []string
	for k := range BackendAttributes[typ] {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// providerArgs lists, per provider type, the provider configuration arguments and
// nested blocks submitted code may set. Credentials, identities, tenants, and
// endpoints are left out on purpose. Providers not listed may set only alias.
var providerArgs = map[string]map[string]bool{
	"azurerm": setOf("alias", "features", "subscription_id", "resource_provider_registrations",
		"resource_providers_to_register", "skip_provider_registration", "storage_use_azuread",
		"disable_correlation_request_id", "disable_terraform_partner_id", "partner_id"),
	"azuread": setOf("alias", "disable_terraform_partner_id", "partner_id"),
	"azapi": setOf("alias", "subscription_id", "default_location", "default_tags", "default_name",
		"disable_correlation_request_id", "disable_terraform_partner_id", "partner_id",
		"skip_provider_registration", "enable_preflight"),
	"google": setOf("alias", "project", "region", "zone", "default_labels",
		"add_terraform_attribution_label", "terraform_attribution_label_addition_strategy",
		"user_project_override", "billing_project", "request_timeout", "request_reason", "batching"),
	"google-beta": setOf("alias", "project", "region", "zone", "default_labels",
		"add_terraform_attribution_label", "terraform_attribution_label_addition_strategy",
		"user_project_override", "billing_project", "request_timeout", "request_reason", "batching"),
}

// providerBlocks are nested blocks whose contents are free-form behaviour switches.
var providerBlocks = setOf("features", "batching")
