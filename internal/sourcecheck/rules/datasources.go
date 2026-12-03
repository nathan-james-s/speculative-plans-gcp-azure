package rules

// Data sources that return the content of stored objects or secrets, or mint or
// decrypt credentials (FR-014; constitution Principle II).
//
// A plan identity can read what refresh needs: in practice state, and often
// secret values. A data source that returns stored content puts that content in
// plan output, where redaction recognizes only the secrets the runner itself
// loaded and the patterns its scanner knows. Many of these attributes are not
// marked sensitive (object content is not), and a sensitive one can still be
// carried into output in ways the check cannot see. So these types are refused by
// default. An adopter who needs one names it in the catalog's
// data_source_allowlist.
//
// The list covers the providers in the default catalog (azurerm, azuread, google,
// random, null, time, http) and, because adopters add it, the AWS provider. It is
// built from the providers' schemas: a type is listed when reading content,
// secret values, or credentials is what it is for. Types that describe a resource
// and also expose its access keys (azurerm_storage_account, azurerm_cosmosdb_account,
// azurerm_kubernetes_cluster, ...) are not listed: they fill those attributes only
// for an identity that may list keys, which a read-only plan identity may not, and
// refusing them would refuse most real configurations. terraform_remote_state and
// external have rules of their own and are never allowed.
var contentDataSources = map[string]string{ // #nosec G101 -- data source type names and reasons, not credentials
	// Google Cloud Storage object content. The state of every unit in a
	// workspace is an object the plan identity can read.
	"google_storage_bucket_object_content":  "reads the content of a storage object",
	"google_storage_bucket_object_contents": "reads the content of storage objects",
	"google_storage_bucket_object":          "has a content attribute for a storage object",
	// Secret and parameter values.
	"google_secret_manager_secret_version":                       "reads a secret's value",
	"google_secret_manager_secret_version_access":                "reads a secret's value",
	"google_secret_manager_regional_secret_version":              "reads a secret's value",
	"google_secret_manager_regional_secret_version_access":       "reads a secret's value",
	"google_parameter_manager_parameter_version":                 "reads a stored parameter's value",
	"google_parameter_manager_parameter_version_render":          "reads a stored parameter's value and the secrets it refers to",
	"google_parameter_manager_regional_parameter_version":        "reads a stored parameter's value",
	"google_parameter_manager_regional_parameter_version_render": "reads a stored parameter's value and the secrets it refers to",
	"google_composer_user_workloads_secret":                      "reads a secret's value",
	"google_iap_client":                                          "reads an OAuth client secret",
	"google_vmwareengine_nsx_credentials":                        "reads administrator credentials",
	"google_vmwareengine_vcenter_credentials":                    "reads administrator credentials",
	"google_runtimeconfig_variable":                              "reads a stored configuration value",
	// A VM's serial console output, where boot scripts often print secrets.
	"google_compute_instance_serial_port": "reads a VM's serial console output",
	// Decryption and credentials made with the runner's identity.
	"google_kms_secret":                   "decrypts data with a KMS key",
	"google_kms_secret_asymmetric":        "decrypts data with a KMS key",
	"google_client_config":                "returns the runner's own access token",
	"google_service_account_access_token": "issues an access token for a service account",
	"google_service_account_id_token":     "issues an identity token",
	"google_service_account_jwt":          "signs a token as a service account",
	"google_storage_object_signed_url":    "signs a URL that grants access to a storage object",

	// Azure Key Vault and other stored values.
	"azurerm_key_vault_secret":           "reads a secret's value",
	"azurerm_key_vault_certificate_data": "reads a certificate's private key",
	"azurerm_key_vault_encrypted_value":  "decrypts data with a Key Vault key",
	"azurerm_app_configuration_key":      "reads a stored configuration value",
	"azurerm_app_configuration_keys":     "reads stored configuration values",
	"azurerm_storage_table_entity":       "reads a stored table entity",
	"azurerm_storage_table_entities":     "reads stored table entities",
	"azurerm_function_app_host_keys":     "reads a function app's access keys",
	"azurerm_source_control_token":       "reads a source control token",
	// Automation account variables, which are often credentials.
	"azurerm_automation_variable_bool":     "reads a stored automation variable's value",
	"azurerm_automation_variable_datetime": "reads a stored automation variable's value",
	"azurerm_automation_variable_int":      "reads a stored automation variable's value",
	"azurerm_automation_variable_object":   "reads a stored automation variable's value",
	"azurerm_automation_variable_string":   "reads a stored automation variable's value",
	"azurerm_automation_variables":         "reads stored automation variables' values",
	// Credentials minted from keys.
	"azurerm_storage_account_sas":                "signs a storage access token",
	"azurerm_storage_account_blob_container_sas": "signs a storage access token",
	"azurerm_eventhub_sas":                       "signs an Event Hubs access token",

	// AWS.
	"aws_s3_object":                     "reads the content of a storage object",
	"aws_s3_bucket_object":              "reads the content of a storage object",
	"aws_secretsmanager_secret_version": "reads a secret's value",
	"aws_ssm_parameter":                 "reads a stored parameter's value",
	"aws_ssm_parameters_by_path":        "reads stored parameters' values",
	"aws_kms_secrets":                   "decrypts data with a KMS key",
	"aws_ecr_authorization_token":       "issues a registry credential",
	"aws_eks_cluster_auth":              "issues a cluster credential",
}
