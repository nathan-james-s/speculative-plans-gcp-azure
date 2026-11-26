# Warm-runner probe for Azure Container Apps

The Azure warm runner serves one run per container and exits, and relies on Container Apps
to start the next container. This probe measures what Container Apps actually does with a
container that exits on its own. It makes the measurements of the warm-runner spike recorded
in [docs/validation-azure.md](../../docs/validation-azure.md), whose own probe program was
not kept, so that anyone can repeat them. Nothing in the test suites starts it; run it by
hand on a test deployment.

It measures three things:

| Mode | What it measures |
|---|---|
| `restart` | How long Container Apps waits before it starts the next container after one exits (code 0 after `PROBE_RUN_SECONDS`, default 5), and what a restart renews: the writable layer (the warm runner's reuse marker `/var/lib/specplan/warm-used`), `/dev/shm`, System V IPC objects, whether `/proc/sysvipc` is readable, the container ID, and the kernel (boot ID and uptime). |
| `queue` | How quickly a waiting instance picks up a run: it polls a workspace's dispatch queue every `PROBE_POLL_SECONDS` (3), takes one message as the warm runner does (receive with a `PROBE_VISIBILITY_SECONDS` (300) visibility timeout, then delete), records the time from the message's insertion to its receipt, holds it for `PROBE_HOLD_SECONDS` (90) standing in for a run, and exits. With nothing to take for `PROBE_WAIT_SECONDS` (600) it exits too. |
| `report` | Reads the probe's lines from a console log on standard input and prints the restart delays, run times, what each start found, and the pickup times. |

Every mode writes one JSON object per line with a `probe` field (`start`, `exit`, `took`,
`empty`, `error`), so its lines can be picked out of the environment's console log.

**The queue mode takes real runs and never executes them.** A run whose message it takes
stays queued until the platform's sweep fails it. Use a deployment that exists for testing,
and plan only throwaway changes while it runs.

## Cost

Each probe is a Consumption replica of 1 vCPU and 2 GiB that stays up while it runs, billed
per second of vCPU and memory, which is a fixed charge for as long as you leave it. Check the
current Container Apps price for your region before you start, and delete the probe as soon
as you have the logs.

## Build

From the repository root, with the base images from `versions.env`:

```bash
. ./versions.env
docker build --platform linux/amd64 -f tests/warmprobe/Dockerfile \
  --build-arg GO_IMAGE="$RUNNER_GO_IMAGE" --build-arg BASE_IMAGE="$RUNNER_BASE_IMAGE" \
  -t <registry>/<path>/warmprobe:<tag> .
docker push <registry>/<path>/warmprobe:<tag>
```

Use a registry the platform's Container Apps environment can pull from, and refer to the
image by digest below.

## Run

Create the probe in the platform's resource group and Container Apps environment with the
warm runner's settings: one replica of 1 vCPU and 2 GiB, no ingress, single revision mode, a
600 s termination grace period, and, for the queue mode, the workspace's plan identity.
Save this as `probe.yaml`, filling in the placeholders:

```yaml
location: <region>
identity:
  type: UserAssigned
  userAssignedIdentities:
    <plan identity resource ID>: {}   # the queue mode only; also used to pull, if allowed
tags:
  app: specplan
  purpose: warm-runner-probe
properties:
  environmentId: <Container Apps environment resource ID>
  configuration:
    activeRevisionsMode: Single
    registries:
      - server: <registry server>
        identity: <identity resource ID that may pull from it>
  template:
    terminationGracePeriodSeconds: 600
    scale:
      minReplicas: 1
      maxReplicas: 1
    containers:
      - name: probe
        image: <registry>/<path>/warmprobe@sha256:<digest>
        args: ["restart"]          # or ["queue"]
        resources:
          cpu: 1
          memory: 2Gi
        env:                       # the queue mode only
          - name: PROBE_QUEUE_URL
            value: https://<platform storage account>.queue.core.windows.net/<workspace queue>
          - name: AZURE_CLIENT_ID
            value: <plan identity client ID>
```

```bash
az containerapp create --name <probe name> --resource-group <platform resource group> --yaml probe.yaml
```

The workspace's queue is named in the deployment's `workspace_identities` output, and its
plan identity's client ID too. For the restart mode, leave it running for at least 30
minutes: the delays grow over the first few exits, and a container that runs for 10 minutes
or more (set `PROBE_RUN_SECONDS=660` for one revision) shows whether they reset. For the
queue mode, dispatch plans in the workspace with `iac plan` while it runs, some while it is
holding a message, and note when you sent each.

## Read the results

Container Apps writes the probe's output to the environment's Log Analytics workspace,
where a line can be queried 3 to 8 minutes after it is written. Fetch the probe's lines and
summarise them:

```bash
az monitor log-analytics query --workspace <Log Analytics workspace customer ID> --output tsv --analytics-query '
union isfuzzy=true ContainerAppConsoleLogs_CL, ContainerAppConsoleLogs
| extend app = tostring(coalesce(column_ifexists("ContainerAppName_s", ""), column_ifexists("ContainerAppName", "")))
| where app == "<probe name>"
| extend line = tostring(coalesce(column_ifexists("Log_s", ""), column_ifexists("Log", "")))
| where line has "\"probe\":"
| project line' > probe-lines.txt
go run ./tests/warmprobe report < probe-lines.txt
```

The restart delays the report prints are from the probe's own exit line to the next start
line. Container Apps' own record of each exit and start, and the back-off state between
them, is in the system log:

```kusto
union isfuzzy=true ContainerAppSystemLogs_CL, ContainerAppSystemLogs
| extend app = tostring(coalesce(column_ifexists("ContainerAppName_s", ""), column_ifexists("ContainerAppName", "")))
| where app == "<probe name>"
| extend reason = tostring(coalesce(column_ifexists("Reason_s", ""), column_ifexists("Reason", "")))
| where reason in ("ContainerTerminated", "ContainerStarted", "BackOff")
| project TimeGenerated, reason
| order by TimeGenerated asc
```

For the queue mode, the report's pickup times are from each message's insertion to its
receipt. Whether a run the probe took also started a job execution (the job's scaler
polling in the same seconds) shows in the job's execution history and in the platform's
records for that run.

## Clean up

```bash
az containerapp delete --name <probe name> --resource-group <platform resource group> --yes
```

Then delete the image from your registry if you pushed it only for this.
