# Runner gates

One runner execution handles one run for one workspace, then exits. The gates run in this
order (`internal/runner/pipeline.go`). No Terragrunt or OpenTofu process can start until the
source check has passed: the process runner is closed until then, and
`internal/runner/gates_test.go` tests that.

```mermaid
flowchart TD
    start(["Execution starts<br/>Azure: claim one message from the workspace queue<br/>GCP: run ID from the execution override"])
    prep["prepare<br/>fixed HOME and TMPDIR, platform CLI config:<br/>providers from the image mirror only"]
    req{"request<br/>read request.json from ws/NAME/runs/ID/<br/>same run ID? same workspace?<br/>caller type allows the operation?"}
    bun{"bundle<br/>extract bundle.tar.zst<br/>and validate it again"}
    sc{"source_check<br/>allowlists, fail closed"}
    open["Tool processes allowed from here on"]
    loc{"location_rule<br/>render Terragrunt with no dependency outputs,<br/>extract each unit's state location,<br/>registered to this workspace?"}
    dep{"dependencies<br/>same-workspace targets with state,<br/>or mock outputs"}
    cred["credentials<br/>load this workspace's secrets,<br/>add each to the scrub set"]
    state["state<br/>no state object: plan on an in-run<br/>local backend, no state is created"]
    gen{"generated code check<br/>Terragrunt prepares each unit with a stand-in<br/>for OpenTofu that starts nothing; the files it<br/>generated pass the source check's rules?"}
    init["init each unit<br/>downloads remote modules, and the root<br/>for a Terragrunt terraform.source"]
    be{"initialised backend check<br/>the backend OpenTofu recorded at init is exactly<br/>the location approved for this workspace?"}
    dl{"downloaded code check<br/>same rules as the source check,<br/>before the unit is planned"}
    plan["plan each unit<br/>-lock=false -input=false<br/>progress chunks: phase, address, counts"]
    show["show -json<br/>add every masked value to the scrub set"]
    pol["plan policy with conftest<br/>pass, warn or fail"]
    red{"build plan text and summary from plan data,<br/>redact: masks, exact-value scrub<br/>with encodings, gitleaks"}
    write["create plan_text, summary, policy chunks"]
    status(["create the status chunk and exit<br/>filesystem, plan file and plan data are discarded"])

    start --> prep --> req
    req -- "yes" --> bun
    req -- "no" --> deniedReq["denied: bundle_validation,<br/>authorization or operation_not_allowed"]
    bun -- "valid" --> sc
    bun -- "invalid" --> deniedBun["denied: bundle_validation"]
    sc -- "pass" --> open --> loc
    sc -- "findings" --> deniedSc["denied: source_policy, with findings"]
    loc -- "yes" --> dep
    loc -- "no" --> deniedLoc["denied: location_rule"]
    dep -- "ok" --> cred
    dep -- "cross-workspace without mocks" --> deniedDep["denied"]
    cred --> state --> gen
    gen -- "pass" --> init --> dl
    gen -- "findings" --> deniedGen["denied: source_policy, with findings"]
    dl -- "pass" --> be
    be -- "same" --> plan
    be -- "different" --> deniedBe["denied: location_rule"]
    dl -- "findings" --> deniedDl["denied: source_policy, with findings<br/>(source.downloaded_module, source.module_manifest)"]
    plan --> show --> pol --> red
    red -- "ok" --> write --> status
    red -- "error" --> failRed["failed: no output is returned"]
    deniedReq --> status
    deniedBun --> status
    deniedSc --> status
    deniedLoc --> status
    deniedDep --> status
    deniedDl --> status
    deniedGen --> status
    deniedBe --> status
    failRed --> status
```

What the outcome becomes:

| Outcome | Run status | Exit code |
|---|---|---|
| Every unit planned, no changes | `succeeded` | 0 |
| At least one unit has changes, none failed | `succeeded` | 2 |
| A unit failed | `failed` | 1 |
| A gate denied the run | `denied`, with the check that denied it | the CLI exits 3 (4 for `authorization` and `operation_not_allowed`) |
| The plan policy failed and the deployment set it to block | `denied`, check `plan_policy` | the CLI exits 3 |
| The run's time limit passed | `timed_out` | the CLI exits 1 |

`rejected` is never a runner outcome: the API sets it when it refuses a request before any
runner starts (authentication, authorization, bundle validation, quota).

The runner holds no role on the record store. It cannot change its own run record; the API
reads the `status` chunk and applies it. See
[contracts/runner.md](../../specs/001-speculative-plan-platform/contracts/runner.md) for the
full contract and [architecture.md](architecture.md) for what each identity can reach.
