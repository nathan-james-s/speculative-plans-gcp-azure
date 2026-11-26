# Spike, GCP: read-only plan on GCS with a managed folder; minimal read roles

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-17 (UTC 2026-11-18). Project: a fresh, organization-less GCP project, region
`us-central1`. Tools: OpenTofu 1.13.9, `hashicorp/google` provider 7.46.x.

Research items tested: [units with no state](../../specs/001-speculative-plan-platform/research.md#r8-units-with-no-state),
[state, records, output on GCP](../../specs/001-speculative-plan-platform/research.md#r22-state-records-output) (managed folder with
`roles/storage.objectViewer`, no lock object), and
[read-only roles for refresh](../../specs/001-speculative-plan-platform/research.md#r27-read-only-roles-for-refresh).

## Setup

- State bucket with uniform bucket-level access, public access prevention, versioning, and
  two managed folders `ws-a/` and `ws-b/`.
- Plan identity `plan-a`: a service account with `roles/storage.objectViewer` on managed
  folder `ws-a/` only, and no project role at the start.
- A sample unit (a bucket, a service account, a Secret Manager secret with one version)
  applied by the deployer with backend `gcs`, prefix `ws-a/unit1`; its state copied to
  `ws-b/unit1`. A second copy of the unit, `ws-a/unit2`, never applied (no state object).
- A Firestore database with one document, to test what project roles can read.
- Every `tofu` command below ran with only the plan identity's access token
  (`GOOGLE_OAUTH_ACCESS_TOKEN`; no other credential in the environment), so the backend and
  the provider both used it.

## Results (measured)

### Read-only plan

| Case | Result |
|---|---|
| (a) `init` + `plan -lock=false` on `ws-a/unit1`, existing state, folder role only | Init and state read succeed. Refresh fails with 403 on `storage.buckets.get`, `iam.serviceAccounts.get`, `secretmanager.secrets.get`, then `secretmanager.versions.get`. |
| (a) same, plus a project custom role with exactly those four permissions | **`No changes.`**, exit 0. |
| (b) `init` on `ws-a/unit2` (no state object), `-lock=false` given to plan | **Fails at `tofu init`**, before plan: `writing "gs://…/ws-a/unit2/default.tflock" failed: 403 … storage.objects.create`. The decision on units with no state confirmed, and the failure comes earlier than it says. |
| (c) `plan` with locking on (no `-lock=false`) | Hangs at `Acquiring state lock` (killed after more than 5 minutes; `-lock-timeout=20s` did not end it). No lock object was created. |
| (c) `state push -lock=false -force` of the pulled state | Exit 0 but **no write** (identical serial, so nothing to persist; object generation unchanged). With the serial bumped: `Failed to persist state … 403`. |
| (c) `apply -lock=false -replace=…` | Provider call fails (`iam.serviceAccounts.delete` 403) and `Failed to save state … 403`. |
| (c) direct JSON API as `plan-a`: create `default.tflock` / overwrite `default.tfstate` / create any object under `ws-a/` / start a resumable upload / delete the state | All **403**. |
| (d) `init` on `ws-b/unit1` | Fails: `storage.objects.list` 403 on the bucket. Direct read of `ws-b/unit1/default.tfstate`: **403**. List with prefix `ws-b/` or no prefix: **403**. List with prefix `ws-a/`: allowed. |

### Read roles

With the project roles research.md prescribed (`roles/viewer` and `roles/iam.securityReviewer`)
added to `plan-a`:

| Probe as `plan-a` | Result |
|---|---|
| Firestore `GET …/documents/runs/r1` | **200, document returned** |
| List `ws-b/` in the state bucket | **200, `ws-b/unit1/default.tfstate` listed** |
| Read `ws-b/unit1/default.tfstate` | **200, other workspace's state returned** |
| Access the secret version payload | 403 |

Why: `roles/viewer` includes `datastore.entities.get` and `datastore.entities.list` (every
Firestore document in the project), and every new bucket's IAM policy grants
`roles/storage.legacyObjectReader` and `roles/storage.legacyBucketReader` to the convenience
member `projectViewer:<project>`, so any project viewer reads every object in every bucket
that keeps the default policy. `roles/iam.securityReviewer` also includes
`storage.objects.list` (names of every object in every bucket) and `getIamPolicy` on
everything. Managed-folder IAM can only add access; it can't take this away.

## Decisions

1. **The decision on units with no state holds**: a read-only identity can't plan a unit with no state against the real
   backend; it fails at `init` writing the lock. The runner must check `StateExists` (object
   `<prefix>/default.tfstate`, readable with `objectViewer`) **before `tofu init`** and use the
   in-run local backend when it is absent.
2. **The managed-folder design holds**: `roles/storage.objectViewer` on a managed folder gives read and list inside
   that folder and nothing else; no lock, no state write, even with `-lock=false` removed.
   The runner must always pass `-lock=false` (and use its own timeout): with locking on the
   backend does not fail fast, it hangs.
3. **The read-only roles decision is contradicted** and was not used on GCP. `roles/viewer` on a project
   that holds the platform's Firestore database, the platform bucket, or any other
   workspace's state breaks Principle IV and FR-049/FR-050. Instead:
   - Each workspace's plan identity gets a **custom "plan reader" role** with an explicit
     list of control-plane read permissions (no `datastore.entities.*`, no
     `storage.objects.*`, no `secretmanager.versions.access`, no `run.executions.*`), created
     in each read-scope project, plus `storage.objectViewer` on its own state folders.
     Measured minimal set for the sample above: `storage.buckets.get`,
     `iam.serviceAccounts.get`, `secretmanager.secrets.get`, `secretmanager.versions.get`.
     Adopters add more through `extra_read_actions`, which the GCP root accepts too.
   - The platform bucket's IAM drops the `projectViewer`/`projectEditor` convenience members
     (authoritative bindings for the legacy reader roles).
   - Adopters' state buckets must not keep `projectViewer` legacy bindings if any plan
     identity has a project role there; the docs and the conformance suite must cover this.
   - This needed a spec change to the read-only roles decision and to `extra_read_actions`
     ("Azure only"); the decision has since been revised to this design.
4. Minimal roles for the sample estate, GCP half: the four permissions above
   refreshed a bucket, a service account, a secret, and a secret version with no changes.
   Refreshing `google_secret_manager_secret_version` did **not** need
   `secretmanager.versions.access` with provider 7.46.

All spike resources (buckets, service accounts, the secret, the Firestore database, the
custom role, and the project bindings) were destroyed; the custom role is soft-deleted for
7 days by GCP.
