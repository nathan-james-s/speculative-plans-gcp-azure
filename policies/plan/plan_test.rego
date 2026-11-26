package main

change(addr, typ, actions) := {
	"address": addr,
	"mode": "managed",
	"type": typ,
	"change": {"actions": actions},
}

test_no_changes_pass if {
	count(deny) == 0 with input as {"resource_changes": []}
	count(warn) == 0 with input as {"resource_changes": []}
}

test_create_and_update_pass if {
	inp := {"resource_changes": [
		change("azurerm_storage_account.a", "azurerm_storage_account", ["create"]),
		change("google_storage_bucket.b", "google_storage_bucket", ["update"]),
	]}
	count(deny) == 0 with input as inp
	count(warn) == 0 with input as inp
}

test_destroy_protected_denied if {
	inp := {"resource_changes": [change("google_storage_bucket.state", "google_storage_bucket", ["delete"])]}
	deny == {"google_storage_bucket.state would be destroyed, and google_storage_bucket is a protected resource type"} with input as inp
}

test_replace_protected_denied if {
	inp := {"resource_changes": [change("azurerm_key_vault.kv", "azurerm_key_vault", ["delete", "create"])]}
	count(deny) == 1 with input as inp
}

test_destroy_other_warns if {
	inp := {"resource_changes": [change("terraform_data.x", "terraform_data", ["delete"])]}
	count(deny) == 0 with input as inp
	warn == {"terraform_data.x would be destroyed"} with input as inp
}

test_data_sources_ignored if {
	inp := {"resource_changes": [{
		"address": "data.google_storage_bucket.b",
		"mode": "data",
		"type": "google_storage_bucket",
		"change": {"actions": ["delete"]},
	}]}
	count(deny) == 0 with input as inp
}

test_messages_never_quote_values if {
	inp := {"resource_changes": [{
		"address": "azurerm_key_vault.kv",
		"mode": "managed",
		"type": "azurerm_key_vault",
		"change": {"actions": ["delete"], "before": {"secret": "do-not-print-me"}},
	}]}
	some msg in deny with input as inp
	not contains(msg, "do-not-print-me")
}
