# Example variables for deploy/gcp. Copy to terraform.tfvars and edit.
# Names and IDs below are placeholders: replace each with your own, or delete the
# entry (the workspace's read scope and credential, the GitHub repository, the
# service caller), because the root creates grants and records for every entry.
# "README" below is deploy/gcp/README.md.

project_id = "my-specplan-project"
region     = "us-central1"

# Until signed releases exist the root deploys placeholder images; set real
# digests after `make images` and a push to your registry. An Artifact Registry
# repository in this project needs no extra grant (README, "Images"):
# images = {
#   planapi = "us-central1-docker.pkg.dev/my-specplan-project/specplan/planapi@sha256:<digest>"
#   runner  = "us-central1-docker.pkg.dev/my-specplan-project/specplan/runner@sha256:<digest>"
# }

# Or pull the public release images through Artifact Registry remote repositories
# in this project (no fixed cost; README, "Image mirror"):
# image_mirror = true

# Browser sign-in with a Desktop OAuth client created once in the console. Google
# wants the client's (non-confidential) secret too; it reaches developers through
# the login_config output (README, "Developer sign-in").
# oauth_client_id     = "<number>-<id>.apps.googleusercontent.com"
# oauth_client_secret = "<desktop client secret>"

admins = ["google:platform-admin@example.com"]

workspaces = {
  payments-dev = {
    state_locations = [
      # The bucket needs uniform bucket-level access; the root creates a managed
      # folder for the prefix and grants the plan identity read-only access to it.
      { backend = "gcs", bucket = "example-state", prefix = "payments-dev/" },
    ]
    # Projects the plan identity may read for refresh, with a custom plan-reader
    # role (control-plane reads only).
    read_scopes = ["my-payments-dev-project"]
    developers  = ["google:dev@example.com"]
    third_party_credentials = {
      # Secret container is created; add the value yourself:
      #   gcloud secrets versions add atlas-readonly-public --data-file=-
      MONGODB_ATLAS_PUBLIC_KEY = "atlas-readonly-public"
    }
    extra_read_actions  = []
    run_timeout_minutes = 30
    # Keep one runner of this workspace waiting so a run starts in seconds: a Cloud
    # Run worker pool, about 33 USD a month in us-central1 at its default size of
    # 1 vCPU and 1 GiB (docs/deploy-gcp.md, "The warm runner"). The job stays the
    # fallback.
    warm_runner = false
  }
}

trusted_github_repositories = [
  { owner_id = "1234567", repository_id = "89012345", workspace = "payments-dev", operations = ["plan"] },
]

service_callers = [
  {
    principal      = "google:drift-scheduler@my-specplan-project.iam.gserviceaccount.com"
    workspace      = "payments-dev"
    operations     = ["drift"]
    runs_per_hour  = 12
    max_concurrent = 2
  },
]

# Service-caller runs per workspace must stay below the workspace's run limit, so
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

# The sample estate (off by default): a state bucket, the workspaces payments-dev
# and network-prod, a stand-in apply identity, and the conformance suite's test
# callers. The admins become developers of both sample workspaces. Set it to
# true to try the platform or run the conformance suite; leave it off for a
# production deployment.
deploy_sample_estate = false

tags = { team = "platform" }
