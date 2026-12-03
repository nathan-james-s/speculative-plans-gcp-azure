# Plan-time validation across variables (contracts/deploy-variables.md). Each rule
# is a precondition, so a bad variables file fails `plan` before anything changes.

locals {
  all_locations = flatten([for ws, w in local.workspaces : [for l in w.state_locations : {
    workspace = ws
    backend   = l.backend
    store     = l.backend == "gcs" ? "gcs/${l.bucket}" : "azurerm/${l.account}/${l.container}"
    prefix    = l.prefix
    l         = l
  }]])

  # For every backend a prefix is empty (the whole bucket or container) or ends
  # in "/", as internal/model/location.go requires: "payments" would also cover
  # "payments-old/".
  bad_locations = [for x in local.all_locations : "${x.workspace}: ${x.store}/${x.prefix}" if !(
    (x.backend == "gcs" && x.l.bucket != "" && x.l.account == "" && x.l.container == "") ||
    (x.backend == "azurerm" && x.l.account != "" && x.l.container != "" && x.l.bucket == "")
    ) || !(x.prefix == "" || endswith(x.prefix, "/")) || startswith(x.prefix, "/") || strcontains(x.prefix, "..")
  ]

  overlapping = distinct(flatten([for i, a in local.all_locations : [
    for j, b in local.all_locations : "${a.workspace} and ${b.workspace} (${a.store})"
    if j > i && a.store == b.store && (startswith(a.prefix, b.prefix) || startswith(b.prefix, a.prefix))
  ]]))

  azurerm_workspaces = distinct([for x in local.all_locations : x.workspace if x.backend == "azurerm"])

  # A state location's own subscription_id is a deploy/azure setting. Here the
  # Azure plan identities and their read access are created by
  # deploy/crosscloud/gcp-host-azure-state in one subscription,
  # azure_state.subscription_id, and nothing reads a per-location one: it is
  # refused on every backend rather than dropped. The adopter's workspaces
  # only: the sample estate's locations have no such attribute.
  location_subscription_ids = flatten([for ws, w in var.workspaces : [for l in w.state_locations :
    "${ws}: ${l.backend == "gcs" ? "gcs/${l.bucket}" : "azurerm/${l.account}/${l.container}"}/${l.prefix}" if l.subscription_id != ""
  ]])

  # The platform bucket is named <name>-platform-<8 hex> (modules/gcp-platform,
  # random_id with 4 bytes), so it can be recognised before it exists. As a
  # state location it would give a workspace's runner read access to every
  # run's inputs and output (prefix "" or "ws/") or to every upload
  # ("content/"). modules/gcp-workspace also refuses the bucket by its real
  # name.
  platform_bucket_re = "^${var.name}-platform-[0-9a-f]{8}$"
  platform_bucket_locations = distinct([for x in local.all_locations : "${x.workspace}: ${x.l.bucket}" if
  x.backend == "gcs" && can(regex(local.platform_bucket_re, x.l.bucket))])

  # client_ids names the Azure plan identity of a workspace with azurerm state;
  # a key for any other workspace would be ignored.
  stray_client_ids = var.azure_state == null ? [] : [for ws in keys(var.azure_state.client_ids) : ws if !contains(local.azurerm_workspaces, ws)]

  # The Google ID token a runner exchanges at Entra is valid for one hour, and
  # the azurerm provider reads ARM_OIDC_TOKEN_FILE_PATH once, when it is
  # configured (internal/cloud/gcp, PrepareAzure). A run with azurerm state
  # must therefore end within the token's hour.
  long_azure_runs = [for ws in local.azurerm_workspaces : ws if local.workspaces[ws].run_timeout_minutes > 60]

  # Project IDs (optionally domain-scoped, example.com:project-id), never
  # numbers or resource names: each gets a custom role.
  project_id_re   = "^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$"
  bad_read_scopes = flatten([for ws, w in local.workspaces : [for s in w.read_scopes : "${ws}: ${s}" if !can(regex(local.project_id_re, s))]])

  bad_workspace_names = [for ws in keys(local.workspaces) : ws if !can(regex("^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$", ws))]
  empty_workspaces    = [for ws, w in local.workspaces : ws if length(w.state_locations) == 0]

  # The principals this host's Plan API can produce, lowercased: google:<email>
  # from Google ID tokens, and github:<owner id>/<repository id> from GitHub
  # Actions tokens (cloud agents, never developers). The API trusts only the
  # issuers in main.tf (local.issuers): Google, and GitHub when repositories are
  # trusted. No Entra issuer is configured on this host, so no token can ever
  # become an entra: or entra:agent: principal, and an assignment to one would
  # be dead configuration; they are refused. modules/gcp-workspace still accepts
  # them (and escapes their colons), for cross-cloud callers later.
  principal_re  = "^(google:|github:)[a-z0-9.@_/+-]+$"
  entra_re      = "^entra:"
  bad_principal = [for p in flatten([for w in local.workspaces : w.developers]) : p if !can(regex("^google:[a-z0-9.@_/+-]+$", p))]
  entra_principals = distinct([for p in concat(var.admins, flatten([for w in local.workspaces : w.developers]), [for s in var.service_callers : s.principal]) :
  p if can(regex(local.entra_re, p))])
  github_id_re = "^[1-9][0-9]{0,19}$" # canonical decimal, as internal/auth/github.go builds it
  bad_agent_grants = [for r in var.trusted_github_repositories : "${r.owner_id}/${r.repository_id}" if
    length(r.operations) == 0 || length(setsubtract(r.operations, ["plan", "drift"])) > 0 ||
  !contains(keys(local.workspaces), r.workspace) || !can(regex(local.github_id_re, r.owner_id)) || !can(regex(local.github_id_re, r.repository_id))]

  bad_service_grants = [for s in var.service_callers : s.principal if
    length(s.operations) == 0 || length(setsubtract(s.operations, ["plan", "drift"])) > 0 ||
    !contains(keys(local.workspaces), s.workspace) || !can(regex("^google:[a-z0-9.@_/+-]+$", s.principal)) ||
  s.runs_per_hour <= 0 || s.max_concurrent <= 0]

  duplicate_assignments = flatten([for ws, as in local.assignments : [
    for p in distinct([for a in as : a.principal]) : "${p} in ${ws}" if length([for a in as : a if a.principal == p]) > 1
  ]])

  bad_secret_ids = [for id in local.secret_ids : id if !can(regex("^[A-Za-z0-9_-]{1,255}$", id))]
  # UPPER_CASE, or TF_VAR_ and an OpenTofu variable name; never a name the
  # runner refuses (internal/runner/lockdown.go ForbiddenCredential): the
  # variables that steer the tools, and, in any case, the variables that
  # configure cloud authentication (GOOGLE_, GCLOUD_, CLOUDSDK_, GCE_, ARM_,
  # AZURE_, MSI_, IMDS_, IDENTITY_, AWS_, ACTIONS_ID_TOKEN_, SYSTEM_OIDC,
  # SYSTEM_ACCESSTOKEN). Only the platform's own federation sets those: a
  # runner plans as its workspace's own identity only. tests/consistency keeps
  # this expression and the runner's lists in step.
  bad_env_names = flatten([for w in local.workspaces : [for k in keys(w.third_party_credentials) : k
    if !can(regex("^([A-Z_][A-Z0-9_]*|TF_VAR_[A-Za-z_][A-Za-z0-9_-]*)$", k)) ||
  can(regex("^(TF_CLI_ARGS|TF_LOG|TF_PLUGIN|TG_|TERRAGRUNT_|GITLEAKS_|GIT_|LD_|DYLD_|SSL_CERT_|CONFTEST_)|^(HOME|PATH|TMPDIR|TF_CLI_CONFIG_FILE|TERRAFORM_CONFIG|TF_DATA_DIR|TF_REATTACH_PROVIDERS|TF_WORKSPACE|TF_IN_AUTOMATION|TF_INPUT|CHECKPOINT_DISABLE|TF_REGISTRY_DISCOVERY_RETRY|TF_REGISTRY_CLIENT_TIMEOUT|TF_PROVIDER_DOWNLOAD_RETRY|NO_COLOR|SHELL|ENV|BASH_ENV|HTTP_PROXY|HTTPS_PROXY|NO_PROXY|http_proxy|https_proxy|no_proxy)$|(?i:^(ARM_|AZURE_|MSI_|IMDS_|IDENTITY_|GOOGLE_|GCLOUD_|CLOUDSDK_|GCE_|AWS_|ACTIONS_ID_TOKEN_|SYSTEM_OIDC)|^(SYSTEM_ACCESSTOKEN)$)", k))]])

  # modules/read-actions is the rule, shared with the permission drift check.
  bad_read_actions = flatten([for ws, w in local.workspaces : [for a in w.extra_read_actions : "${ws}: ${a}"
  if contains(module.read_actions.refused, a)]])
  bad_base_permissions = [for p in local.base_read_permissions : p if contains(module.read_actions.refused, p)]
  # extra_read_actions go into the plan-reader role, which modules/gcp-workspace
  # creates only in the workspace's read_scopes: with none they would grant
  # nothing, so they are refused rather than dropped (as on deploy/azure).
  read_actions_without_a_scope = sort([for ws, w in local.workspaces : ws if length(w.extra_read_actions) > 0 && length(w.read_scopes) == 0])

  # One range on both hosts (deploy/azure uses the same).
  bad_timeouts = [for ws, w in local.workspaces : ws if w.run_timeout_minutes < 5 || w.run_timeout_minutes > 120 || floor(w.run_timeout_minutes) != w.run_timeout_minutes]

  module_source_allowlists = [for ws, w in local.workspaces : ws if length(w.module_source_allowlist) > 0]

  # catalog.data_source_allowlist names data source types: <provider>_<name>
  # in lowercase. terraform_remote_state and external have source check rules
  # of their own that no allowlist lifts (internal/sourcecheck/rules), so
  # naming them would be ignored; they are refused instead.
  bad_data_source_types = [for t in var.catalog.data_source_allowlist : t if
  !can(regex("^[a-z][a-z0-9]*_[a-z0-9_]*[a-z0-9]$", t)) || contains(["terraform_remote_state", "external"], t)]

  # Third-party credentials mapped to TF_VAR_<name> become an input variable
  # of the unit, which the configuration can put in any attribute or output
  # (check "tf_var_credentials" below). The adopter's workspaces only: the
  # sample estate's planted secret is a TF_VAR_ on purpose, because the
  # conformance suite checks that redaction scrubs it from plan output.
  tf_var_credentials = sort(flatten([for ws, w in var.workspaces : [
  for k in keys(w.third_party_credentials) : "${ws}: ${k}" if can(regex("^TF_VAR_[A-Za-z_][A-Za-z0-9_-]*$", k))]]))

  # Cloud Run pulls only from Artifact Registry, Container Registry (gcr.io),
  # and Docker Hub. Any other registry (ghcr.io, quay.io, ...) fails when Cloud
  # Run creates the service or job, after a long apply; image_mirror serves
  # such images through Artifact Registry instead.
  cloud_run_registry_re = "^([a-z0-9-]+-docker\\.pkg\\.dev|([a-z]+\\.)?gcr\\.io|docker\\.io|index\\.docker\\.io|registry-1\\.docker\\.io)$"
  unpullable_images = var.image_mirror ? [] : [for i in [var.images.planapi, var.images.runner] : i
  if !can(regex(local.cloud_run_registry_re, split("/", i)[0]))]
}

resource "terraform_data" "validation" {
  lifecycle {
    precondition {
      condition     = length(local.bad_workspace_names) == 0
      error_message = "Workspace names use lowercase letters, digits, and hyphens, 3-40 characters: ${join(", ", local.bad_workspace_names)}."
    }
    precondition {
      condition     = length(local.empty_workspaces) == 0
      error_message = "Every workspace needs at least one state location: ${join(", ", local.empty_workspaces)}."
    }
    precondition {
      condition     = length(local.bad_locations) == 0
      error_message = "Malformed state locations (gcs needs bucket, azurerm needs account and container; for both the prefix is empty or ends in \"/\", with no leading \"/\" or \"..\"): ${join("; ", local.bad_locations)}."
    }
    precondition {
      condition     = length(local.location_subscription_ids) == 0
      error_message = "A state location's subscription_id is not available on the GCP host: every azurerm state account of the deployment is in azure_state.subscription_id, where deploy/crosscloud/gcp-host-azure-state creates the plan identities, and a location's own value would be ignored. Remove it from: ${join("; ", local.location_subscription_ids)}."
    }
    precondition {
      condition     = length(local.overlapping) == 0
      error_message = "State locations overlap across or within workspaces: ${join("; ", local.overlapping)}."
    }
    # Azure state needs the federation root (modules/gcp-workspace/azure_state.tf).
    precondition {
      condition     = length(local.azurerm_workspaces) == 0 || var.azure_state != null
      error_message = "Workspaces with azurerm state need azure_state and deploy/crosscloud/gcp-host-azure-state: ${join(", ", local.azurerm_workspaces)}."
    }
    precondition {
      condition     = length(local.platform_bucket_locations) == 0
      error_message = "A state location can't be in the platform's own bucket (${var.name}-platform-<8 hex digits>): the workspace's runner would read other runs' inputs and output. Keep state in a bucket of its own: ${join(", ", local.platform_bucket_locations)}."
    }
    precondition {
      condition     = length(local.stray_client_ids) == 0
      error_message = "azure_state.client_ids names workspaces with no azurerm state location, so nothing would use them; remove them, or add the workspace's azurerm state: ${join(", ", local.stray_client_ids)}."
    }
    precondition {
      condition     = var.azure_state == null || local.hardened
      error_message = "azure_state needs profile = \"hardened\": on the minimal profile runners reach Google APIs only, so they can't reach Entra or Azure Blob Storage and every plan of azurerm state would fail. The hardened profile adds Entra, Resource Manager, and the state accounts to the runners' allowlist (docs/deploy-gcp.md)."
    }
    precondition {
      condition     = length(local.long_azure_runs) == 0
      error_message = "run_timeout_minutes is at most 60 for a workspace with azurerm state: the Google ID token its runner exchanges at Entra is valid for one hour, and the Azure tools read it once. Refused: ${join(", ", local.long_azure_runs)}."
    }
    precondition {
      condition     = length(local.bad_read_scopes) == 0
      error_message = "read_scopes are GCP project IDs (6-30 lowercase letters, digits, and hyphens, starting with a letter; optionally domain-scoped, example.com:project-id), not project numbers or resource names: ${join(", ", local.bad_read_scopes)}."
    }
    precondition {
      condition     = length(local.entra_principals) == 0
      error_message = "The GCP host signs callers in with Google identities (and GitHub tokens for cloud agents) only: it trusts no Entra issuer, so an entra: or entra:agent: principal could never call it. Use google:<email> for people and service accounts. Refused: ${join(", ", local.entra_principals)}."
    }
    precondition {
      condition     = length(local.bad_principal) == 0
      error_message = "Developers must be google:<email> in lowercase; GitHub repositories are always cloud agents and can't be developers: ${join(", ", local.bad_principal)}."
    }
    precondition {
      condition     = length(local.bad_agent_grants) == 0
      error_message = "Cloud agents need GitHub's numeric owner and repository IDs (no leading zeros), an existing workspace, and only plan or drift (never generate): ${join(", ", local.bad_agent_grants)}."
    }
    precondition {
      condition     = length(local.bad_service_grants) == 0
      error_message = "Service callers need a lowercase google:<email> principal (GitHub repositories go in trusted_github_repositories), an existing workspace, only plan or drift (never generate), and positive quotas: ${join(", ", local.bad_service_grants)}."
    }
    precondition {
      condition     = length(local.duplicate_assignments) == 0
      error_message = "A principal may have only one assignment per workspace (across developers, trusted_github_repositories, and service_callers): ${join(", ", local.duplicate_assignments)}."
    }
    precondition {
      condition     = length(local.bad_secret_ids) == 0 && length(local.bad_env_names) == 0
      error_message = "Third-party credentials map an environment variable (UPPER_CASE, or TF_VAR_<variable name>) to a Secret Manager ID (letters, digits, - and _); variables that steer the tools (TF_CLI_ARGS*, TF_LOG*, TG_*, GIT_*, HOME, PATH, proxies, ...) or configure cloud authentication (GOOGLE_*, GCLOUD_*, CLOUDSDK_*, GCE_*, ARM_*, AZURE_*, MSI_*, IMDS_*, IDENTITY_*, AWS_*, ACTIONS_ID_TOKEN_*, SYSTEM_OIDC*, SYSTEM_ACCESSTOKEN, in any case; only the platform's own federation sets those) can't be set: ${join(", ", concat(local.bad_secret_ids, local.bad_env_names))}."
    }
    precondition {
      condition     = length(local.bad_read_actions) == 0
      error_message = "extra_read_actions may only be ${module.read_actions.message}. Refused: ${join(", ", local.bad_read_actions)}."
    }
    precondition {
      condition     = length(local.read_actions_without_a_scope) == 0
      error_message = "extra_read_actions are granted only in the workspace's read_scopes, and these workspaces have none, so the actions would grant nothing: ${join(", ", local.read_actions_without_a_scope)}. Add read_scopes or remove extra_read_actions."
    }
    # The base list is held to the same rule, so a change to it can't add what
    # an admin could not.
    precondition {
      condition     = length(local.bad_base_permissions) == 0
      error_message = "base_read_permissions in main.tf break the read-only rule (modules/read-actions): ${join(", ", local.bad_base_permissions)}."
    }
    precondition {
      condition     = length(local.bad_timeouts) == 0
      error_message = "run_timeout_minutes must be a whole number from 5 to 120: ${join(", ", local.bad_timeouts)}."
    }
    precondition {
      condition     = !var.deploy_sample_estate || length(setintersection(keys(var.workspaces), local.sample_workspace_names)) == 0
      error_message = "With deploy_sample_estate = true the root adds the sample workspaces ${join(" and ", local.sample_workspace_names)}; rename your workspace ${join(", ", setintersection(keys(var.workspaces), local.sample_workspace_names))} or set deploy_sample_estate = false."
    }
    # The profile switch and the hardened profile (hardened.tf).
    precondition {
      condition     = local.hardened || length(var.catalog.egress_destinations) == 0
      error_message = "catalog.egress_destinations needs profile = \"hardened\": on the minimal profile runners reach Google APIs only, and nothing would enforce the list. Leave it empty, or set profile = \"hardened\"."
    }
    precondition {
      condition     = length(local.bad_egress_destinations) == 0
      error_message = "catalog.egress_destinations are exact, lowercase host names, allowed on TCP 443 by TLS server name: no wildcard, IP address, port, or scheme. Google APIs (*.googleapis.com) are always reachable and are left out, and so are .internal names. Refused: ${join(", ", local.bad_egress_destinations)}."
    }
    precondition {
      condition     = !local.hardened || length(local.bad_azure_accounts) == 0
      error_message = "azurerm state locations need a storage account name of 3-24 lowercase letters and digits (its blob endpoint is allowlisted by name): ${join(", ", local.bad_azure_accounts)}."
    }
    precondition {
      condition     = length(local.runner_destinations) <= 200
      error_message = "At most 200 egress destinations (catalog.egress_destinations plus the Azure state names) are supported."
    }
    precondition {
      condition     = local.hardened || jsonencode(var.hardened) == jsonencode({ restrict_platform_storage = false, storage_allowed_cidrs = [], protect_audit_data = true, proxy_machine_type = "e2-micro", proxy_zone = "" })
      error_message = "hardened settings apply to profile = \"hardened\" only; leave hardened unset on the minimal profile."
    }
    # storage_allowed_cidrs feeds only the bucket's IP filter.
    precondition {
      condition     = var.hardened.restrict_platform_storage || length(var.hardened.storage_allowed_cidrs) == 0
      error_message = "hardened.storage_allowed_cidrs is used only by hardened.restrict_platform_storage, which is off (its default): set restrict_platform_storage = true (the deployer then needs roles/storage.admin; see docs/deploy-gcp.md), or remove storage_allowed_cidrs."
    }
    precondition {
      condition     = !local.hardened || !var.hardened.restrict_platform_storage || length(var.hardened.storage_allowed_cidrs) > 0
      error_message = "hardened.restrict_platform_storage limits the platform bucket to the platform's network, and Terraform reads and changes that bucket from where you run it: list the public ranges you deploy and operate from in hardened.storage_allowed_cidrs (or set restrict_platform_storage = false; see docs/deploy-gcp.md)."
    }
    precondition {
      condition     = length(local.bad_storage_cidrs) == 0
      error_message = "hardened.storage_allowed_cidrs must be CIDR ranges narrower than the whole internet: ${join(", ", local.bad_storage_cidrs)}."
    }
    precondition {
      condition     = !local.hardened || !var.hardened.restrict_platform_storage || var.preflight_owner_via_group || local.deployer_email == "-" || local.deployer_is_storage_admin
      error_message = "hardened.restrict_platform_storage sets the platform bucket's IP filter, which needs storage.buckets.setIpFilter and getIpFilter. roles/owner does not include them: grant the deployer ${local.deployer_email} roles/storage.admin on project ${var.project_id} (or a custom role with both), or set restrict_platform_storage = false. Set preflight_owner_via_group = true if it holds them through a group."
    }
    # Settings with no effect yet are refused rather than silently ignored.
    precondition {
      condition     = var.deploy_sample_estate || !var.sample_estate_warm_runner
      error_message = "sample_estate_warm_runner turns on the sample estate's warm runner and needs deploy_sample_estate = true; for your own workspaces set workspaces.<name>.warm_runner instead."
    }
    precondition {
      condition     = length(local.bad_data_source_types) == 0
      error_message = "catalog.data_source_allowlist names data source types in lowercase (<provider>_<name>, such as google_storage_bucket_object_content); terraform_remote_state and external have rules of their own and can't be allowed. Refused: ${join(", ", local.bad_data_source_types)}."
    }
    precondition {
      condition     = length(local.module_source_allowlists) == 0
      error_message = "workspaces.*.module_source_allowlist is not available yet (nothing enforces a per-workspace list); put module sources in catalog.module_sources: ${join(", ", local.module_source_allowlists)}."
    }
    precondition {
      condition     = var.budget == null
      error_message = "budget is not available on the GCP host: a budget needs billing-account rights, which this root never asks for. Create one in Cloud Billing (README, \"Cost controls\") and leave budget unset."
    }
    precondition {
      condition     = var.log_daily_cap_gb == 1
      error_message = "log_daily_cap_gb is not available on the GCP host: Cloud Logging has no project-level ingestion cap. Leave it at 1; the README shows how to bound log volume."
    }
    precondition {
      condition     = var.oauth_client_secret == "" || var.oauth_client_id != ""
      error_message = "oauth_client_secret belongs to the Desktop OAuth client in oauth_client_id; set oauth_client_id too."
    }
    precondition {
      condition     = var.allow_gcloud_sign_in || var.oauth_client_id != ""
      error_message = "allow_gcloud_sign_in = false needs oauth_client_id: without gcloud's tokens and your own client, no developer could sign in."
    }
    precondition {
      condition     = length(local.unpullable_images) == 0
      error_message = "Cloud Run pulls only from Artifact Registry (<region>-docker.pkg.dev), gcr.io, and Docker Hub, so it can't run ${join(" or ", local.unpullable_images)}. Set image_mirror = true to pull them through an Artifact Registry remote repository in this project, or copy them to Artifact Registry by digest (docs/releases.md)."
    }
  }
}

# A warning, not a refusal: a TF_VAR_ credential is a supported option, but
# every developer of the workspace can read it. The runner scrubs the exact
# value and common encodings from output, but the unit's code receives it as
# an input variable and can transform it (split, reverse, hash, put it in a
# resource name) before it reaches plan output. A provider's own environment
# variable never reaches HCL (docs/operations.md, "Third-party credentials").
check "tf_var_credentials" {
  assert {
    condition     = length(local.tf_var_credentials) == 0
    error_message = "Third-party credentials mapped to TF_VAR_ names (${join(", ", local.tf_var_credentials)}): any developer of the workspace can read such a value in plan output, because the unit's code receives it as an input variable and can transform it past redaction. Prefer the provider's own environment variable where the provider has one (docs/operations.md, \"Third-party credentials\")."
  }
}
