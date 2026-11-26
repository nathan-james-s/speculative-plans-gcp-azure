# modules/gcp-platform

Shared platform resources for the GCP host, minimal profile, and the hooks the hardened profile uses. Used by `deploy/gcp`; each
workspace's identity and runner job come from `modules/gcp-workspace`.

| Resource | Notes |
|---|---|
| Project services | Cloud Resource Manager, Cloud Scheduler, Compute Engine, Cloud DNS, Firestore, IAM, IAM Credentials, Cloud Logging, Cloud Run, Secret Manager, Cloud Storage (plus Artifact Registry with `image_mirror`, and Pub/Sub when `warm_workspaces` is not empty). Left enabled on destroy. |
| Warm runner settings | With `warm_workspaces` (workspaces whose warm runner is on, from `deploy/gcp`): the API's `SPECPLAN_STORES` gains `warm_topics` (`projects/<project>/topics/<name>-ws-{workspace}-warm`) and `warm_workspaces` (the list, comma-separated), so it offers those workspaces' runs to their warm instances after starting the job. Empty (the default), nothing changes. |
| Default compute service account | With `deprivilege_default_service_accounts` (default on), its automatic `roles/editor` grant is removed. Nothing in the platform runs as it. Not restored on destroy. |
| Firestore database `<name>-records` | Native mode, in `region`. Registry, assignments, runs, audit. `firestore_database` overrides the ID. Delete protection on with `protect_audit_data`, off otherwise. |
| Bucket `<name>-platform-<hex>` | Uploaded content, run inputs, run output. Uniform bucket-level access, public access prevention, soft delete off, lifecycle rule deleting `ws/` and `content/` after `retention.output_days`. `roles/storage.legacyBucketReader` and `legacyObjectReader` are authoritative with only the API as member, so project viewers can't read it. `force_destroy` unless `protect_audit_data`. |
| Data Access audit logs | `ADMIN_READ`, `DATA_READ`, and `DATA_WRITE` for Cloud Storage, Secret Manager, and Firestore (configured under `datastore.googleapis.com`, which covers Native mode; Google refuses an audit config for `firestore.googleapis.com`) in the project, with no exempted member. |
| Audit log copy (`logging.tf`) | Log bucket `<name>-audit-<hex>` (global, unlocked, kept `retention.audit_days`; `deletion_policy = "PREVENT"` with `protect_audit_data`) and a sink taking only the API's `jsonPayload.audit=true` lines. With `exclude_api_request_logs` (default on), an exclusion keeps Cloud Run's request logs of the API below 500 out of `_Default`. |
| Sweep trigger (`sweep.tf`) | Cloud Scheduler job `<name>-sweep` calling `POST <api_url>/internal/sweep` every `sweep_interval_minutes` (15) with an OIDC token for service account `<name>-sweep`, which holds no role and is the API's `SPECPLAN_SWEEP_PRINCIPALS`. |
| Plan API service account `<name>-api` | `roles/datastore.user` with an IAM condition on this database only; `roles/storage.objectUser` on the platform bucket. No key. No Secret Manager access. |
| Cloud Run service `<name>-api` | Scales 0 to `api_max_instances`; 1 vCPU, 512 MiB, CPU only during requests; 3600 s request timeout; image by digest. Cloud Run's invoker check is off because the API authenticates every request itself against `issuers`. |
| Network | VPC `<name>-vpc` (never the default network), subnet `<name>-runners` (`subnet_cidr`, default `10.8.0.0/24`) with Private Google Access and VPC Flow Logs, an egress rule allowing TCP 443 to `199.36.153.8/30`, a deny-all egress rule (without firewall rules logging, which Direct VPC egress does not support), and a private DNS zone mapping `*.googleapis.com` to `private.googleapis.com`. No Cloud NAT. |
| Image mirror | With `image_mirror`: one Artifact Registry remote repository per upstream registry (`<name>-mirror-<host>`), anonymous, no fixed charge. The `images` output gives the rewritten references `<region>-docker.pkg.dev/<project>/<repository>/<path>@<same digest>`. Refused for images already in Artifact Registry or `gcr.io`. |

Hardened profile (`hardened`, set by `deploy/gcp` from `modules/gcp-hardened`; null on
minimal, where nothing below changes): the API service gets Direct VPC egress for all
traffic through the subnet and tag it is given, and with `storage_ip_filter` the platform
bucket gets bucket IP filtering (`Enabled`, no service-agent or cross-organization bypass)
allowing the runner subnet, the given VPC ranges, and the given public CIDRs. The `network`
output (network ID, runner range, runner tag) is what `modules/gcp-hardened` reads; it is
kept apart from `workspace_inputs`, which depends on the bucket.

`protect_audit_data` (default `false`; `deploy/gcp` sets it on the hardened profile) keeps
audit data from `destroy`: Firestore delete protection on, no `force_destroy` on the
platform bucket, `deletion_policy = "PREVENT"` on the audit log bucket, and
`terraform_data.audit_protection` (`audit_protection.tf`), a marker with `prevent_destroy`
that makes any plan deleting it, or replacing one of the three, fail at plan time, so a
`destroy` deletes nothing. Remove the marker from state, turn the setting off and apply
before a destroy.

The API's configuration (`SPECPLAN_*`, including the catalog with its
`data_source_allowlist`, trusted issuers, admins, rate limits,
`SPECPLAN_SERVICE_MAX_CONCURRENT_PER_WORKSPACE`, retention, and
`SPECPLAN_TRUSTED_PROXY_HOPS = 1`, Cloud Run's own front end) is in the `api_settings`
output; it holds no secret. Cloud Run pulls images with its own service agent, which can
read Artifact Registry in its own project, so no platform identity gets a registry role.

Outputs: `api_url` (the deterministic Cloud Run URL, also the audience for service callers
and GitHub tokens), `api_settings`, `api_max_instances`, `images`, `image_mirror`, `logs`,
`data_access_logs`, `api_service_account`, `bucket`, `database`, `stores`, `services` (the
APIs it enables), `network`, `storage_ip_filter`, `destroy_protection`, `workspace_inputs`
(everything `modules/gcp-workspace` needs), and `project_ready` and `project_with_apis`: the
project ID once the project is prepared (the second unknown until the APIs exist, for a data
source that must be read after them). A caller that must wait for the platform references
one of those instead of `depends_on` the whole module: the workspaces' create-before-destroy
grants would otherwise force create-before-destroy on everything here, and the plan policy
archive, replaced that way under its one fixed name, would be deleted right after it is
written.

## Labels

Every resource that can carry labels gets `labels`: the bucket, the Cloud Run service and
its revisions, the private DNS zone, and the image mirror's repositories. These types
cannot carry labels and are not labelled: project services, IAM members, bindings, audit
configs and member removals, service accounts, the Firestore database (it takes Resource
Manager tags, not labels), the log bucket, sink and exclusion, the VPC, subnet, firewall
rules and DNS record sets, the Cloud Scheduler job, and the plan policy object (objects
have metadata, not labels). `random_id`, `time_sleep` and `terraform_data` create nothing in the cloud.

## Plan policy archive

With `plan_policy_archive` set (`policy.tf`), the module uploads the adopter's policy
archive to the platform bucket as `policy/plan-policy.tar.gz`, outside `ws/` and
`content/` (so the lifecycle rule never deletes it), with no content encoding (Cloud
Storage could otherwise decompress it on download and the runner's digest check would
fail). The deployer's Owner role is enough to write it. `modules/gcp-workspace` grants
each runner a read of that object only. The `plan_policy_archive` output carries the
name and the SHA-256; `plan_policy_object` shows the object for review. Without it
nothing is created.

Idle cost: about 0.20 USD a month for the private DNS zone; everything else scales to
zero or stays within free tiers at low volume (see `docs/cost.md`).

`tests/` checks the module offline with mocked providers: `platform.tftest.hcl` (retention,
logs, sweep, image mirror), `hardened.tftest.hcl` (the hardened hooks), and
`guarantees.tftest.hcl` (each hardening setting, the labels per resource type, and destroy
protection), so changing one of those settings fails the tests. The mirror has not served
images to Cloud Run on a real deployment yet.
