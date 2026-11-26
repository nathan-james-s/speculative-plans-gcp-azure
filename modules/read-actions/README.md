# read-actions

The rule for `extra_read_actions`: which permissions an admin may add to a workspace's plan
identity (FR-010, FR-012). It is an allowlist, kept as data in [`rules.json`](rules.json).
`deploy/azure`, `deploy/gcp`, `modules/azure-workspace`, and `modules/gcp-workspace` refuse
what it refuses at plan time, and the permission drift check
(`tests/conformance/permcheck`, `ReadActionAllowed`) applies the same rule to a live
deployment. permcheck's tests fail if its copy differs from `rules.json`, and both run
[`tests/corpus.json`](tests/corpus.json).

| Host | Accepted |
|---|---|
| Azure | Control-plane actions ending in `/read`, with no wildcards. No list action: every one the azurerm provider uses for refresh returns a key, a SAS, or settings that can hold one, and a storage key can write state. Reader already grants `*/read` on the read scopes, so on Azure an extra entry adds nothing. |
| GCP | `service.resource.verb` with the verb exactly `get`, `list`, or `getIamPolicy`, and not under a refused prefix: objects, Firestore, Cloud Run executions and tasks, log entries, Kubernetes secrets, and services whose `get` returns keys or user records. |

Inputs: `host` (`azure` or `gcp`) and `actions`. Outputs: `refused`, `allowed`, and
`message` (what the rule accepts, for error messages). The module creates nothing.
