# Starter plan policy, evaluated by the runner with conftest on each unit's plan
# data (`tofu show -json`), after the plan and before output is redacted.
#
# Adopters replace or extend this file. Whether a `deny` blocks the run is set by
# the deployment (`plan_policy_bundle`); by default it is reported only.
#
# Messages are shown to the caller after redaction. Quote addresses and types,
# never attribute values: plan data holds sensitive values in cleartext.
package main

# Resource types whose destruction is denied. Edit to suit the estate.
protected_types := {
	"azurerm_resource_group",
	"azurerm_key_vault",
	"azurerm_storage_account",
	"azurerm_mssql_server",
	"azurerm_mssql_database",
	"azurerm_postgresql_flexible_server",
	"azurerm_cosmosdb_account",
	"google_project",
	"google_storage_bucket",
	"google_sql_database_instance",
	"google_kms_key_ring",
	"google_kms_crypto_key",
}

# Managed resources the plan destroys, including replacements.
destroyed contains rc if {
	some rc in input.resource_changes
	rc.mode == "managed"
	"delete" in rc.change.actions
}

deny contains msg if {
	some rc in destroyed
	protected_types[rc.type]
	msg := sprintf("%s would be destroyed, and %s is a protected resource type", [rc.address, rc.type])
}

warn contains msg if {
	some rc in destroyed
	not protected_types[rc.type]
	msg := sprintf("%s would be destroyed", [rc.address])
}
