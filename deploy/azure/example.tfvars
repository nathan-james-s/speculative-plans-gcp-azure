# Copy to terraform.tfvars and fill in. *.tfvars files other than this example
# are ignored by git.

subscription_id = "00000000-0000-0000-0000-000000000000"
tenant_id       = "00000000-0000-0000-0000-000000000000"
location        = "eastus"

# name    = "specplan"   # prefix for resource names, 3-16 characters
# profile = "minimal"    # hardened is opt-in

# Images by digest. The defaults are public placeholders that prove the
# infrastructure deploys; set released images to run plans.
# images = {
#   planapi = "ghcr.io/<owner>/speculative-plans-gcp-azure/planapi@sha256:<digest>"
#   runner  = "ghcr.io/<owner>/speculative-plans-gcp-azure/runner@sha256:<digest>"
# }

# Images in a private Azure Container Registry in this subscription (push them
# there first). The API and each workspace identity get AcrPull on it.
# image_registry = {
#   server = "<name>.azurecr.io"
#   id     = "/subscriptions/<id>/resourceGroups/<rg>/providers/Microsoft.ContainerRegistry/registries/<name>"
# }

# Or let the root create a registry that caches the public release images (ACR
# Basic, about 5.07 USD a month). Not together with image_registry; README,
# "Image mirror".
# image_mirror = true

admins = ["entra:00000000-0000-0000-0000-000000000000"]

workspaces = {
  payments-dev = {
    state_locations = [
      { backend = "azurerm", account = "stexamplestate", container = "payments-dev" },
      # Or a prefix of a container other workspaces share (README, "Shared state
      # containers"); prefixes may not overlap:
      # { backend = "azurerm", account = "stexamplestate", container = "tfstate", prefix = "payments-dev/" },
    ]
    # Subscriptions (or resource groups) the plan identity may read.
    read_scopes = ["00000000-0000-0000-0000-000000000000"]
    developers  = ["entra:00000000-0000-0000-0000-000000000000"]
    # Environment variable => Key Vault secret name. The apply creates each
    # secret with the placeholder value "unset"; set its value with
    # `az keyvault secret set` (docs/deploy-azure.md, "After apply").
    third_party_credentials = {
      # MONGODB_ATLAS_PUBLIC_KEY = "atlas-readonly-public"
      # TF_VAR_db_password       = "payments-db-readonly"
    }
    extra_read_actions  = []
    run_timeout_minutes = 30
  }
}

# Providers units may use. The source check denies any other. The default is every
# provider in the runner image's mirror (images/runner/providers.hcl); set this to
# allow fewer, or to match a custom image.
# catalog = {
#   providers = ["hashicorp/azurerm", "hashicorp/azuread", "hashicorp/random"]
# }

# trusted_github_repositories = [
#   { owner_id = "1234567", repository_id = "7654321", workspace = "payments-dev", operations = ["plan"] },
# ]

# Managed identities or service principals (entra:<object id>), or Entra agent
# identities (entra:agent:<client id>), which are recorded as cloud agents.
# service_callers = [
#   { principal = "entra:<object id>", workspace = "payments-dev", operations = ["drift"], runs_per_hour = 12, max_concurrent = 2 },
# ]

# Service-caller runs per workspace must stay below the runner job's limit, so
# scheduled runs never fill it.
# rate_limits = {
#   requests_per_minute                  = 120
#   max_concurrent_runs                  = 10
#   workspace_max_concurrent_runs        = 10
#   service_max_concurrent_per_workspace = 3
# }

# blocking = true makes a plan policy failure fail the run. The source is the
# starter policy in the runner image, or your own policy archive, uploaded to
# platform storage and checked against its SHA-256 by every runner
# (docs/operations.md, "The plan policy").
# plan_policy_bundle = { source = "starter", blocking = true }
# plan_policy_bundle = {
#   source   = "archive"
#   archive  = { path = "plan-policy.tar.gz", sha256 = "<the 64 hex digits>" }
#   blocking = true
# }

# api_allowed_cidrs = ["203.0.113.0/24"]
# budget            = { monthly_amount = 50, alert_emails = ["platform-team@example.com"] }
# log_daily_cap_gb  = 1
# api_max_instances = 5

# The sample estate (off by default): state storage with access logs, a stand-in
# apply identity, a workload resource group, and the workspaces payments-dev and
# network-prod, whose developers are the admins. Set it to true to try the
# platform; leave it off for a deployment you keep. With it on, rename or
# remove the payments-dev workspace above: the plan refuses a workspace of
# your own with a sample workspace's name.
deploy_sample_estate = false
