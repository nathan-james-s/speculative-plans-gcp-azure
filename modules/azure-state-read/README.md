# modules/azure-state-read

The read-only grant a plan identity holds on `azurerm` state, defined once: the role and,
per state location prefix, the ABAC condition. It creates nothing.
[modules/azure-workspace](../azure-workspace) uses it for state in the platform's
subscription, and [deploy/crosssub/azure-state](../../deploy/crosssub/azure-state) for state
in another subscription, so the grant is the same wherever the state is.

| Output | Notes |
|---|---|
| `role` | `Storage Blob Data Reader`: `blobs/read` only, so no write, no delete, and no lease (a state lock needs `blobs/write`). |
| `conditions` | Map of prefix to condition (version 2.0): blob reads whose path starts with the prefix, and list requests whose request prefix starts with it (`tofu init` lists blobs, and a list request has no blob path). `null` for an empty prefix, the whole container. |

| Variable | Notes |
|---|---|
| `prefixes` | State location prefixes. Each is empty or ends in `/`, with no leading `/`, `..`, quotes, or backslashes, since it is written into the condition between single quotes. |

Nothing here can carry tags. `tests/state_read.tftest.hcl` checks the outputs and the
refusals offline.
