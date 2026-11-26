# Spike, local half: sensitive and write-only attributes in generated configuration

This page is a dated record of an experiment run while the platform was being designed, kept
as the evidence behind a design decision. It is for readers who want to check that evidence;
you do not need it to deploy or operate the platform. It describes the code, names, and
defaults of its date, which may have changed since: current behaviour is in
[decisions.md](../decisions.md) and the deployment guides.

Date: 2026-11-20. No cloud: OpenTofu 1.13.9 and Terragrunt 1.2.2 on macOS arm64, providers
from a local filesystem mirror. Providers: the built-in `terraform_data`, and
`hashicorp/random` 3.9.1 from the runner image's catalog (`images/runner/providers.hcl`;
`tls` and `local` are not in it). The schemas of `hashicorp/azurerm` 5.14.0 and
`hashicorp/google` 7.46.2 were read offline with `tofu providers schema -json`, and
OpenTofu's generator was read at the `v1.13.9` tag (`internal/genconfig`).

Research item: [import and generate](../../specs/001-speculative-plan-platform/research.md#r11-importgenerate) ("write-only attributes are untested").

## What OpenTofu writes

Every `plan -generate-config-out=FILE` below also ran with `-lock=false -input=false
-detailed-exitcode -json -out=PLANFILE`, as the runner runs it.

| Case | Result (measured unless marked "source") |
|---|---|
| `import { to = terraform_data.x, id = "abc-123" }` | Exit 2 with `-detailed-exitcode` (an import counts as a change). The file has a two-line header comment, then `# __generated__ by OpenTofu from "abc-123"` above `resource "terraform_data" "x" { input = null, triggers_replace = null }`. The import ID is in a comment. |
| `import { to = random_password.db, id = "<password>" }` | The import ID **is** the password, and it is in the header comment. The block omits `result` and `bcrypt_hash` (computed-only and sensitive) and has `length = 24`: the password's length, in clear. In `show -json` of the plan, `after.result` is the password with `after_sensitive.result = true`, and `importing.id` is the password too. |
| Import ID from a sensitive variable | Refused: "The import id cannot be sensitive." |
| The plan fails after generating (here: the refused import above) | The file is **still written**, with the resources that were generated. A developer needs it to fix conflicting generated arguments, so the runner returns it on failure too. |
| `show -json` of the plan | Every generated resource change carries `generated_config`, the same block without the comment. The runner reads the file instead, so it has one path for success and failure; plan data never leaves the runner either way. |
| `import` of an address already in state with no configuration | Fails: "Resource has no configuration … This is a bug in OpenTofu". Nothing is generated. State unchanged (checksum compared). |
| State after any of the above | Unchanged. `plan` never writes state; the runner's `-out` file and the generated file are outside the bundle and discarded. |
| Required or optional attribute that the schema marks sensitive, or whose value is marked (source: `writeConfigAttributesFromExisting`) | `name = null # sensitive`. Nested attribute types: `name = {} # sensitive` / `[] # sensitive`; a marked element of a collection: `{}, # sensitive`; a marked nested block: `name {} # sensitive`. Values are never written for them. |
| Write-only attribute (source: `writeOnlyComment`) | Its state value is always null, so `name = null # write-only`, or `null # sensitive write-only` when it is also sensitive. |
| Computed-only attribute | Left out, sensitive or not. |

Write-only attributes exist only in cloud providers among the catalog's providers:
`azurerm` 5.14.0 has 8 (for example `azurerm_key_vault_secret.value_wo`,
`azurerm_mssql_server.administrator_login_password_wo`), `google` 7.46.2 has 21 (for
example `google_compute_ssl_certificate.private_key_wo`,
`google_secret_manager_secret_version.secret_data_wo`). **Most are not marked sensitive in
the schema** (7 of `azurerm`'s 8, none of `google`'s 21), so a redaction keyed on
`sensitive` alone would miss them; OpenTofu writes null for them anyway because no state holds their values.
`azurerm` has 539 required or optional sensitive attributes, `google` 236.

`tofu validate` against `azurerm` 5.14.0 accepts both an `ephemeral = true, sensitive = true`
variable and a plain sensitive variable in `value_wo`.

## Redaction design (implemented in `internal/runner/generate*.go`)

The generated file is redacted in two layers, then by the same pipeline as plan output:

1. **Structural**, on the parsed HCL (`hclwrite`), using the provider schemas the runner
   already reads with `providers schema -json`:
   - every attribute that the schema marks `sensitive` or `write_only`, and every attribute
     that OpenTofu marked `# sensitive` or `# write-only`, becomes `var.<type>_<name>_<attr>`
     whatever value was written for it. A nested attribute type whose schema has a sensitive
     member is replaced whole unless every such member already became a variable;
   - each replacement gets a `variable` block at the end with a description that names the
     resource and attribute, the schema type when it has one, `sensitive = true`, and for
     write-only attributes `ephemeral = true`;
   - a marked element inside a collection (`{}, # sensitive`) has no name to bind; it stays
     empty and the plan text lists it;
   - **every comment is removed** (`#`, `//`, `/* */`), which takes OpenTofu's import-ID
     comment with it;
   - the result must parse as HCL.
2. **The plan's redaction**: the generated text joins the same batch as the plan text and
   summary: exact-value scrubbing of every loaded secret and every masked value from the
   plan (including the imported `result` above), in plain, base64, hex, URL and JSON forms,
   then gitleaks, then the scrubber once more on the way into the chunk.

It fails closed: if the file can't be read (it must be a regular file under the run's own
directory, opened through an `os.Root`, at most 4 MiB), doesn't parse, or the schemas can't
be read, no configuration is returned and the unit fails with a note. The configuration
travels only in `generated` chunks and the `generated` fields of results and of the
`generate_config` tool.

Tests that try to break it: `internal/runner/generate_config_test.go` (values a careless
generator wrote for sensitive and nested-sensitive attributes, comments of every kind,
name collisions, invalid HCL), `internal/runner/generate_test.go` (the planted secret in an
import-ID comment, base64 and hex in unmarked attributes, a symlink planted in place of the
generated file, an oversized file, a plan that fails after generating, refusal for every
caller type but developer and local agent), and `tests/e2e/generate_test.go` with the real
tools: generate on the unit whose state holds the planted secret, with the secret and its
base64 as import IDs, checks every chunk kind, the CLI output and the logs for every form
of it and that the state directory is unchanged. With `SPECPLAN_PROVIDER_MIRROR` set to a
mirror holding `hashicorp/random`, the same suite imports a `random_password` and checks
that the password appears nowhere.

## Residual risks

- **Unmarked secrets.** An attribute the provider does not mark sensitive or write-only is
  written in clear. If it holds a secret that the runner did not load and that is not masked
  in the plan, only gitleaks stands between it and the caller. Metadata about a secret, such
  as `random_password.length`, is returned.
- **Values in the plan text.** The plan text of a generate run is the usual plan text and
  follows the usual rules; it does not show import IDs.

## Still to prove with real cloud providers

- What `azurerm` and `google` return on import for resources with sensitive and write-only
  attributes (for example `azurerm_key_vault_secret`, `azurerm_linux_virtual_machine`,
  `google_secret_manager_secret_version`, `google_sql_user`): that the generated file has
  `null # sensitive` / `null # write-only` for them, as the source says, and that the
  structural layer turns each into a variable. This needs a read-only import of real
  resources in each cloud with the plan identity's roles.
- Whether those imports need read actions beyond the workspace's plan role (research.md's read-only roles decision), for
  example reading a secret's value to import a secret version, and whether such an action
  should be granted at all: the value would sit in plan data under a mask.
- Generate end to end on a deployed Azure and GCP host (the runner image, its mirror, and a
  real backend), including a unit with existing state.

**Covered since**: generate end to end on deployed hosts. It ran on real deployments of both
hosts with the sample's `import-example` unit, which uses the built-in `terraform_data`
([validation-azure.md](../validation-azure.md#run-of-2026-11-22),
[validation-gcp.md](../validation-gcp.md#plans-drift-checks-units-generate)). **Not covered
yet**: generate with real cloud providers (`azurerm`, `google`), so the first two items above
are still open.

## A side finding

OpenTofu talks to providers over a Unix socket in `TMPDIR`. The runner sets `TMPDIR` inside
the run's directory, so a long work directory (as under Go's `t.TempDir()` on macOS) passes
the socket path limit (104 bytes on macOS, 108 on Linux) and every provider fails to start
("Unrecognized remote plugin message"); the built-in `terraform_data` is unaffected, which
is why the local suite never hit it. The random-provider test works in a short directory.
The runner's production work directory should stay short.
