# Decisions: security, cost, and convenience defaults

Some defaults trade a little security for a lower bill or an easier first deployment, or the
other way round. This page lists each one: what the default is, why, what it costs or risks,
and how to change it. The guarantees themselves (read-only plan identities, callers who never
see state or secrets, one identity per workspace) are not on this list: they hold whatever
you set here. See [security-model.md](security-model.md) for how they are enforced.

Every entry is a decision the project has made. The most important limit of the GCP host
comes first.

## Read this first: on GCP, runners can reach every Google API

On the GCP host's `minimal` profile, a runner can reach **every Google API
(`*.googleapis.com`) and no other host**. Two consequences:

- **Only Google providers work.** A unit that uses a provider calling a non-Google API (a SaaS
  provider, `azurerm`, `http` to a non-Google host) cannot refresh, and module sources outside
  Google cannot be downloaded. Keep modules in the repository.
- **Code that got past the source check could copy data to a bucket in another project.** The
  firewall works on Google's address range, which every project shares, so it cannot tell your
  projects from anyone else's. What the runner could copy is what its workspace's identity can
  read: that workspace's state and read scopes.

Closing this needs VPC Service Controls, which exist only at organization level, or a paid
proxy whose fixed cost is above the platform's idle-cost limit. Neither fits a one-project
deployment, so this is an accepted exception
([how it was decided](#how-these-decisions-were-made)). If it is not acceptable for a workspace, do not
plan that workspace on the GCP minimal profile. The GCP `hardened` profile lets runners reach
named hosts outside Google too, but it does not close this: Google APIs stay reachable the
same way on both profiles.

## Network and exposure

### Azure minimal profile: runner egress is not restricted

- **Default.** On the Azure host's `minimal` profile a runner can open a connection to any
  internet address. This is the one exception to "runners reach only allowlisted
  destinations" in the project's constitution.
- **Why.** Any egress control on Azure (a custom network, NAT gateway, firewall, or proxy)
  needs a custom-network Container Apps environment, which has a fixed monthly charge. A
  sidecar proxy is no boundary, because the containers of a job share a network namespace.
- **Cost or risk.** Code that got past the source check could send whatever its workspace's
  identity can read to any address. The source check, mirror-only providers, and the
  module-source allowlist still apply. The conformance suite reports it as a documented
  exception.
- **How to change it.** Use the GCP host, or the Azure `hardened` profile (below). See
  [security-model.md](security-model.md#the-azure-minimal-egress-exception).

### Azure hardened profile: a proxy VM, not a firewall product

- **Default.** `profile = "hardened"` sends every outbound connection of the Container Apps
  environment through one small VM that allowlists by TLS server name, and puts the
  environment on a subnet with Storage and Key Vault service endpoints, so the platform's
  storage account and vault can refuse other networks. See
  [deploy-azure.md](deploy-azure.md#the-hardened-profile).
- **Why.** It is the only name-based egress control that fits under the 50 USD a month idle
  limit. Azure Firewall Basic (about 288 USD a month), a NAT gateway (about 33 USD, and still
  no names), API Management, and private endpoints for storage and Key Vault (about 7.30 USD
  each) were each ruled out on cost. A sidecar proxy is no boundary, because the containers of
  a job share a network namespace.
- **Cost or risk.** About 30 USD a month idle with the default VM size, almost all of it fixed:
  the environment's load balancer and public IP, which Azure adds to any custom-network
  environment, then the VM and its disk ([cost.md](cost.md#azure-hardened-profile)). One VM
  is a single point of failure for runs (not for the API's ingress): if it stops, plans fail
  until it is back; Azure restarts it after host maintenance. It is patched by Azure
  (critical and security updates, with a reboot when one needs it), which also briefly stops
  egress.
- **How to change it.** `hardened.proxy_vm_size` picks the VM. Burstable sizes are the
  cheapest; a subscription may have no quota for them, and then the cheapest size it can use
  costs more (see [cost.md](cost.md#azure-hardened-profile)). The plan checks the size's
  vCPU quota before anything is created and, when it has none, names the family, how to ask
  for quota, and the cheapest size that has quota with its cost
  ([Azure host defaults](#azure-hardened-profile-the-proxy-size-is-checked-against-quota)).

### Azure hardened profile: what the allowlist cannot see

- **Default.** Three paths are outside the proxy: DNS (runners resolve any name through Azure
  DNS), the Storage and Key Vault service endpoints (traffic to any storage account or vault in
  the region goes straight to the service), and the multi-tenant Microsoft names the platform
  itself needs (`login.microsoftonline.com`, `management.azure.com`, `graph.microsoft.com`,
  the image registry).
- **Why.** Blocking DNS needs a resolver or DNS policy with its own charge, and Container Apps
  needs Azure DNS for itself. The service endpoints are what let the storage and vault
  firewalls admit the platform's subnet; private endpoints instead would cost about 22 USD a
  month for three. The Microsoft names are how the platform signs in, pulls its images, and
  refreshes Azure resources.
- **Cost or risk.** Code that got past the source check and held another tenant's or account's
  credentials could send data to that tenant's storage, vault, or Azure Resource Manager, or
  leak a few bytes per lookup through DNS. It can no longer reach an arbitrary internet
  address, an IP literal, or a name off the list. This is the same class of limit as GCP's
  [accepted exception](#read-this-first-on-gcp-runners-can-reach-every-google-api), narrower.
- **How to change it.** Keep `catalog.egress_destinations` short and exact. The root refuses a
  wildcard name (such as `*.blob.core.windows.net`) at plan time.
- **Status.** The service endpoint path is an
  [accepted limit of the hardened profile](#accepted-limits-of-the-hardened-profiles).

### Azure: the API address filter admits the region's Logic Apps

- **Default.** When `api_allowed_cidrs` is set, the API's ingress also admits the outbound
  addresses of the sweep's Logic App, which calls `POST /internal/sweep` over the public
  ingress every 15 minutes to finish runs nobody read and apply retention.
- **Why.** Without them the sweep would be refused, unread runs would never finish, and
  retention would stop. A Consumption Logic App has no fixed charge; reaching the API on a
  private path instead (a Standard Logic App in the virtual network, or a private endpoint)
  has a fixed monthly charge.
- **Cost or risk.** No added cost. Those addresses are the Logic Apps outbound addresses of
  the region, shared by every Logic App there, anyone's: a caller from one passes the address
  filter. It still needs a token the API accepts, and the sweep route takes only admins and
  the sweep's own identity, so the filter is narrower than the list alone suggests, not
  bypassed.
- **How to change it.** Leave `api_allowed_cidrs` empty to keep the ingress open to all (every
  request is still authenticated). There is no setting to drop the Logic Apps addresses while
  keeping the sweep.
- **Status.** Run on a real deployment on 2026-11-22 with one client address: the ingress had
  21 address rules (that address and the region's Logic Apps ranges), the sweep succeeded, and
  a plan from the listed address succeeded
  ([validation-azure.md](validation-azure.md#other-checks-on-the-same-deployment)). A request
  from an address outside the list was not tried there.

### Azure hardened profile: operators reach storage from named ranges

- **Default.** On `hardened`, `hardened.operator_cidrs` (required) lists the public ranges that
  may reach the platform storage account besides the environment's subnet. Key Vault admits
  the subnet only.
- **Why.** Terraform writes the registry records into the storage account's table, through its
  data plane, so the machine that applies must get through the firewall. Nothing needs the
  vault's data plane from outside: Terraform and operators set secrets through Azure Resource
  Manager.
- **Cost or risk.** Anyone in an operator range still needs an Entra identity with a data role,
  but the network no longer stops them. A CI system with changing addresses needs a wide range
  or a runner with a fixed address.
- **How to change it.** Keep the list to the addresses you apply from. Set a secret's value
  with `az rest --method put` on the secret's Resource Manager URL
  ([deploy-azure.md](deploy-azure.md#the-hardened-profile)), not `az keyvault secret set`,
  which the vault's firewall refuses.

### GCP minimal profile: egress to every Google API, and nothing else

- **Default.** Runners reach `private.googleapis.com` (199.36.153.8/30) on port 443 and
  nothing else: no other internet host, and no Cloud NAT.
- **Why.** It costs nothing beyond a private DNS zone, and it is what lets plans reach state
  and Google's APIs. See [the summary above](#read-this-first-on-gcp-runners-can-reach-every-google-api).
- **Cost or risk.** Google providers only; data could be copied to another project's bucket by
  code that got past the source check.
- **How to change it.** On the minimal profile `catalog.egress_destinations` is refused. Use
  `profile = "hardened"` to let runners reach named hosts outside Google (next entry). An
  adopter with an organization can put the project in a VPC Service Controls perimeter, which
  is the only way to close the copy to another project's bucket on either profile.

### GCP hardened profile: an egress proxy VM, not a managed firewall product

- **Default.** With `profile = "hardened"`, runners and the Plan API keep the direct path to
  Google APIs, and every other TCP 443 connection is routed to a small VM (e2-micro, no SSH,
  no service account, patched automatically) that reads the TLS server name and connects only
  to names on the list: `catalog.egress_destinations` for runners (plus the Azure names
  below), the token issuers for the API. Anything else (another name, an IP address with no
  name, a listed address under another name, another port) gets no connection.
- **Why.** It is the only name-based control that fits the cost limit in a project without
  an organization. Cloud NGFW FQDN objects allow resolved addresses, so a listed address
  answers under any name (measured), and they program at most 32 addresses per name, so a
  name behind DNS load balancing can fail now and then (one of three connections did in the
  test); Cloud NGFW Enterprise (TLS inspection, URL filtering) does not support Cloud Run
  Direct VPC egress and its endpoint is about 1,278 USD a month; Secure Web Proxy is about
  913 USD a month ([spikes/gcp-hardened.md](spikes/gcp-hardened.md)).
- **Cost or risk.** About 10.4 USD a month at list price for the whole profile, 10.16 USD of
  it the VM, its external address, and its disk; less inside Compute Engine's free tier. The
  VM is one zone: if it is down, runners and the API reach Google APIs only, so non-Google
  destinations fail closed, and a changed list replaces it (about three minutes, measured). A name that fronts many tenants (Azure
  Storage, Entra, Resource Manager, and Google APIs themselves) is not narrowed to one
  tenant: the proxy sees the server name, not the HTTP request.
- **How to change it.** `profile = "minimal"` removes the VM. `hardened.proxy_machine_type`
  and `hardened.proxy_zone` move it.

### GCP hardened profile: limiting platform storage to the platform's network is an opt-in

- **Default.** `hardened.restrict_platform_storage = false`: the hardened profile adds the
  egress proxy and audit data protection, and leaves the platform bucket reachable from any
  network by the identities IAM allows, as on the minimal profile. With `true`, the platform
  bucket gets bucket IP filtering, accepting requests only from the runner and API subnets
  and from `hardened.storage_allowed_cidrs` (where you run Terraform and the operator
  tools), even for identities IAM allows.
- **Why off.** Setting the filter needs `storage.buckets.setIpFilter` and `getIpFilter`,
  which `roles/owner` does not include, so a default hardened apply by an Owner would fail
  at the preflight; the profile must deploy with project Owner alone (constitution
  Principle VI). And the filter has never run on a real deployment: the test deployer
  lacked the role, so it is built and tested offline only.
- **Cost or risk.** Off: platform data (run inputs, bundles, output) is protected by IAM
  alone, as on the minimal profile, and the conformance suite reports the unfiltered bucket
  as a documented exception. On: no charge, but the deployer needs `roles/storage.admin` (or
  a custom role with both permissions), which the preflight checks; administrators do not
  bypass the filter, so a deployer outside `storage_allowed_cidrs` can no longer plan, and
  the root refuses an empty list. Either way, Secret Manager and Firestore have no such
  control without VPC Service Controls, so they stay reachable from anywhere by the
  identities IAM allows.
- **How to change it.** Grant the deployer `roles/storage.admin` and set
  `hardened = { restrict_platform_storage = true, storage_allowed_cidrs = [...] }`.
  `storage_allowed_cidrs` is refused while the restriction is off, since nothing would use
  it.

### GCP: Azure state needs the hardened profile

- **Default.** A workspace with `azurerm` state on the GCP host needs runners to reach
  `login.microsoftonline.com`, the state account's `<account>.blob.core.windows.net`, and
  `management.azure.com`. On the hardened profile the root adds those names to the runners'
  list. On the minimal profile runners reach Google APIs only, so the root refuses
  `azure_state` there at plan time.
- **Why.** The minimal profile's guarantee is "Google APIs and no other host"; opening Azure
  on it would need Cloud NAT and firewall rules for Azure's published address ranges, which
  every Azure customer shares, or the same proxy the hardened profile adds.
- **Cost or risk.** The hardened profile's cost above. Those three names serve every Azure
  tenant and every storage account on the same front end, which routes by the HTTP `Host`
  header (seen from Azure Storage), so code that got past the source check could reach
  another tenant's account there.
- **How to change it.** Use `profile = "hardened"` for a GCP host that plans Azure state.

### The API is public, with authentication in the API

- **Default.** The Plan API has a public address on both hosts. It checks every token itself,
  before reading any body, and limits requests per address before that.
- **Why.** A gateway or load balancer in front of it has a fixed monthly charge above the
  platform's idle-cost goal.
- **Cost or risk.** Anyone can reach the API and make it spend a little on refusing them, up to
  the per-address limit and `api_max_instances`.
- **How to change it.** On Azure, `api_allowed_cidrs` limits client addresses at no extra
  cost. GCP has no free equivalent for Cloud Run, so there is no setting there.

### The limit before authentication is per IPv4 address and per IPv6 /64

- **Default.** The limit before authentication, and the budget of audit records for
  unauthenticated requests, key on the client's IPv4 address or on the /64 network of its
  IPv6 address. The API keeps at most 100,000 such keys per instance; when the table is full
  it drops the tenth used longest ago, and never refuses a new client for lack of room.
- **Why.** One IPv6 customer usually holds a whole /64, so a limit per address is no limit
  for them. Refusing new keys when the table is full would let anyone who fills it lock every
  new client out.
- **Cost or risk.** Clients that share a /64 share a limit. A sender with 100,000 or more
  distinct networks can push other clients' counters out of the table and so reset them; the
  limit after authentication, per caller, is not affected.
- **How to change it.** Not configurable.

### The client address comes from a set number of proxy hops

- **Default.** The per-address limit before authentication keys on the client address, which
  the API takes from `X-Forwarded-For`, counting `SPECPLAN_TRUSTED_PROXY_HOPS` entries from
  the right: the entries the proxies in front of the API appended. Everything to the left of
  them was written by the client and is ignored. The default is 1 on both cloud hosts, whose
  managed front end (Container Apps ingress, Cloud Run) appends one entry; 0 uses the
  connection's own address and ignores the header, which is right only when nothing sits in
  front of the API (the local harness).
- **Why.** A header the client can write can't choose its own limit, and a count that is too
  low (0 behind a front end) would put every client behind one shared limit.
- **Cost or risk.** If you put another proxy in front of the API (a gateway, a load balancer,
  Front Door) without raising the count, every client behind it shares one limit; if the count
  is higher than the proxies really in front, a client can pick its own limit by sending extra
  entries.
- **How to change it.** Set the count to the number of proxies that append to the header, 0 to
  5, through the API's environment. A request with fewer entries than the count did not come
  through the proxies and is keyed on its connection's address.

### GCP: the API trusts one proxy hop

- **Default.** The GCP root sets `SPECPLAN_TRUSTED_PROXY_HOPS = 1` on the API service, on
  both profiles.
- **Why.** A request reaches the API's `run.app` URL through Cloud Run's own front end and
  nothing else: the service takes traffic from the internet directly (no load balancer, no
  API gateway). The hardened profile does not change that. Its proxy VM and the API's Direct
  VPC egress carry the API's outbound connections (to its token issuers) and never a request
  to the API, so they add no entry to `X-Forwarded-For`.
- **Cost or risk.** Google does not document how Cloud Run writes `X-Forwarded-For`. The
  value rests on how Cloud Run behaves, which was checked on a real deployment on
  2026-11-23 ([validation-gcp.md](validation-gcp.md#the-plan-apis-client-address)): the
  container receives the client's header with exactly one entry appended, the address the
  front end saw (`203.0.113.7,<client>` for a forged `203.0.113.7`; several forged headers
  arrive merged into one), and the API keyed every request of a client that forged a
  different address each time on that client's real address, while a second client got a
  limit of its own. If a later change at Google appended more than one entry, every client
  would share the limit of the front end's address; if it replaced the header rather than
  appending, the setting would still pick the right entry.
- **How to change it.** Not a root variable. If you put a load balancer or gateway in front
  of the service, raise the count by the number of proxies it adds. It is the local value
  `trusted_proxy_hops` in `modules/gcp-platform/main.tf`, not a module variable.

### Request bodies: a deadline per route, not a whole-request timeout

- **Default.** The API bounds the time to read a request's headers (10 seconds) and, per
  route, its body: the body must keep arriving (nothing for a minute cuts it off) and must
  finish within a minute plus the route's largest body at 100 KiB a second (about 0.8 Mbit/s).
  For a bundle upload with the default caps (64 MiB plus tar overhead) that is about 15
  minutes. `iac` gives an upload two minutes plus its size at the same rate, and cuts it off
  after two minutes without progress. Other calls keep a two-minute timeout.
- **Why.** One whole-request timeout can't both cut off a stalled request quickly and let the
  largest bundle through on a slow link.
- **Cost or risk.** A client that sends just fast enough holds a connection for up to the
  route's deadline; the per-address limit and `api_max_instances` bound how many. A front end
  may impose its own request time limit, which then applies first.
- **How to change it.** Lower the bundle caps; the deadlines follow them.

### A dispatch whose outcome is unknown leaves the run queued

- **Default.** A run is rejected at once with `not_ready` ("try again") only when the host's
  dispatcher is certain no runner was started and none will be: the request was never sent
  (no token, a malformed run ID), or the host refused it (a quota refusal, a permission or
  not-found answer, a malformed request). Each host's dispatcher decides this for its own
  errors; the API does not interpret them. When the dispatch call fails in a way that may
  have come after the host accepted it (a timeout, a dropped connection, a server error, on
  Azure a 408 answer), the run stays queued: if the runner started, it reports as usual; if
  not, the sweep marks the run `timed_out` once the workspace's run timeout and a grace
  period have passed, and audits its end.
- **Why.** A run recorded as rejected whose runner then ran would execute with its output never
  applied and its audit trail saying it never started. The dispatcher is the only part that
  knows whether its request could have been carried out (for example that it makes exactly
  one attempt, so an answer from the host is the answer to that request).
- **Cost or risk.** A run whose runner never started holds a place in its caller's concurrency
  cap until it times out, and `iac` waits for it as for any queued run.
- **How to change it.** Not configurable.

### A run claim whose outcome is unknown is retried for two minutes

- **Default.** In a workspace with the warm runner on, each runner creates the run's claim
  before it reads anything of the run, and only the runner whose claim is in storage executes
  it. A create can be written and still report an error (its answer was lost), and reading
  the claim back can fail too. Every runner (job or warm, on either host) then tries the
  create and the read-back again, with waits from one second doubling up to 15 seconds, for
  up to two minutes: finding its own claim means the run is its own, finding another
  runner's means it is taken. A claim that cannot be read is never treated as its own.
- **Why.** Giving up at once lost the run: the claim in storage was the runner's own, so every
  later runner found a claim that was not theirs and executed nothing, and the caller saw
  `queued` until the run timed out. Retrying cannot run a run twice, because the claim is
  created only if absent and never overwritten, so a message that comes back during the
  retries (Azure holds it for 30 seconds) starts a runner that competes for the same claim.
  Two minutes fits inside the five minutes every runner and the API allow past the run's time
  limit.
- **Cost or risk.** A storage outage longer than two minutes, at the moment a run is claimed,
  still loses that run, as any storage outage during a run would: the caller sees it time
  out. While storage is failing, an Azure message that keeps coming back starts a job
  execution each time, each retrying for up to two minutes, until its fifth delivery drops it.
- **How to change it.** Not configurable.

## Identity and sign-in

### GCP: gcloud sign-in is the zero-setup default

- **Default.** `allow_gcloud_sign_in = true`. Developers sign in with
  `gcloud auth print-identity-token`; the deployment needs no console step.
- **Why.** Google's API for creating OAuth clients was shut down and its replacement needs an
  organization, so a client of your own takes one manual step in the console. The default
  keeps the deployment to one apply.
- **Cost or risk.** A gcloud identity token is issued to gcloud's own OAuth client, which every
  gcloud user shares; it is not bound to this deployment. Any other service that accepts
  gcloud identity tokens can therefore replay a developer's token to this API, and this API's
  tokens are good at any such service, for the token's lifetime (one hour). Anyone with a
  Google account can get one; the API then refuses everyone without an assignment. Google
  calls this kind of token development-grade.
- **How to change it.** Create a Desktop OAuth client, set `oauth_client_id` (and
  `oauth_client_secret`), and set `allow_gcloud_sign_in = false`: the API then accepts
  developer tokens issued to your client only. With `oauth_client_id` set and the switch left
  `true`, both clients are accepted, which is useful while developers move over. Service
  callers' tokens are accepted either way. See [deploy-gcp.md](deploy-gcp.md#sign-in-options).

### GCP: Google issues an ID token to any identity

- **Default.** On the GCP host the identity provider cannot be told to refuse an identity:
  Google issues an ID token for any Google account and any audience, even to a deployment's
  own OAuth client.
- **Why.** Restricting who may sign in to a client needs an organization, which a deployment
  into a single project does not assume.
- **Cost or risk.** Harmless on its own: the Plan API checks every token's audience and the
  caller's assignment, so an unassigned caller's token gets nothing (403, audited: one record
  each up to 20 an hour per caller, then a count; see
  [Which requests are audited](#which-requests-are-audited)). The conformance suite reports it
  as a documented exception to FR-057.
- **How to change it.** Not configurable. An adopter with an organization can restrict the
  OAuth consent screen to internal users.

### Azure: device-code sign-in is off

- **Default.** `enable_device_code_login = false`; developers sign in through a browser with
  PKCE.
- **Why.** Device-code flows are a common phishing route.
- **Cost or risk.** No sign-in on machines without a browser.
- **How to change it.** `enable_device_code_login = true` enables `iac login --device`.

### Extra read actions: an allowlist, with no key-listing

- **Default.** `extra_read_actions` is empty, and only an allowlist is accepted: on Azure,
  control-plane actions ending in `/read` (no list action at all); on GCP, `get`, `list`, and
  `getIamPolicy` permissions outside refused prefixes such as objects, Firestore, and secret
  versions. The roots and the permission drift check apply the same rule
  (`modules/read-actions`).
- **Why.** Every list action the azurerm provider uses for refresh returns a key, a SAS, or
  settings that can hold one, and a storage key can write state, which would break the
  read-only guarantee.
- **Cost or risk.** A resource whose refresh needs a key (an Azure storage account's access
  keys, for example) refreshes with those attributes `null` or unknown, which can show as a
  change in a plan.
- **How to change it.** Not configurable.

### The local-agent mark is for the audit trail, not a boundary

- **Default.** A local AI agent runs with its developer's access. On Azure its token comes from
  a separate agent client; on GCP it declares itself with a request header.
- **Why.** The agent acts for the developer, so it gets the developer's access; the mark only
  tells the audit trail which runs an agent started.
- **Cost or risk.** On GCP a developer's tool can leave the header out and be recorded as the
  developer.
- **How to change it.** Not configurable.

## Callers and limits

### One uniform rate limit, held per API instance

- **Default.** Every caller gets the same `rate_limits.requests_per_minute` (120) and
  `rate_limits.max_concurrent_runs` (10). The request limit is counted in each API instance's
  memory, so with several instances running the effective limit is up to
  `api_max_instances` times the setting. Concurrent runs, service-caller quotas, and the
  per-workspace service pool are counted in the record store and hold across instances.
- **Why.** A shared counter would need a cache or database write on every request, which
  costs money at idle or adds latency. The minimal profile accepts the looser bound.
- **Cost or risk.** A caller spread across instances can send more requests than the setting;
  it still cannot start more runs than its concurrency cap or quota allows.
- **How to change it.** Lower `requests_per_minute` or `api_max_instances`. Per-caller
  request limits are not available.

### Scheduled GitHub Actions jobs are cloud agents

- **Default.** Anything that signs in with a GitHub Actions token, including a scheduled
  workflow such as a nightly drift check, is a **cloud agent** (`github:<owner id>/<repository
  id>`), not a service caller. It gets plan and drift check, the per-caller rate limit and
  concurrency cap, and no service-caller quota.
- **Why.** The API can tell a GitHub token's repository, not whether a person or a schedule
  started the job, and GitHub Actions callers need no cloud identity of their own.
- **Cost or risk.** Scheduled GitHub jobs do not draw from the per-workspace service pool
  (`rate_limits.service_max_concurrent_per_workspace`), so a large scheduled matrix competes
  with interactive plans for the runner job up to each caller's concurrency cap.
- **How to change it.** Run scheduled work as a **service caller** (an Azure managed identity
  or service principal, or a Google service account, listed in `service_callers` with
  `runs_per_hour` and `max_concurrent`) to put it under a quota and the service pool.

### Azure: Entra Agent ID is off

- **Default.** `enable_agent_id = false`. Cloud agents use GitHub's tokens, or an agent
  identity you create yourself and list in `service_callers`.
- **Why.** Creating agent identity blueprints and agent identities needs Microsoft Graph
  Agent ID permissions (or an Agent ID role), which a deployer with only the right to
  register applications doesn't have; with the switch on by default, the default deploy
  would need more than that. On a real tenant the objects have been created with those
  permissions, and on 2026-11-24 an agent identity's token was accepted by a deployment
  ([validation-azure.md](validation-azure.md#entra-agent-id-end-to-end)). Adding the
  runtime's credential to a blueprint needs one more Graph permission,
  `AgentIdentityBlueprint.AddRemoveCreds.All` ([spikes/agent-id.md](spikes/agent-id.md)).
- **Cost or risk.** None by default. Turned on: nine more Graph application permissions for
  the deployer, which an administrator must consent to; no licence and no charge. Each
  agent identity can plan and drift-check its own workspace only, and nothing else on the
  platform or in Azure. A sponsor change gives the agent a new client ID. Each workspace's
  agent has its own blueprint, which gets no credential from the deployment; whoever adds
  one can act as that workspace's agent, so treat it like a GitHub repository's right to
  plan.
- **How to change it.** `enable_agent_id = true` with a sponsor for every workspace in
  `agent_sponsors`; see [deploy-azure.md](deploy-azure.md#the-agent-id-switch).

### Which requests are audited

- **Default.** Every request that starts a run, changes something, or is refused for a
  signed-in caller is audited, and so is every finished run. The first time each caller
  fetches a run's result is audited once. Status polls, `whoami`, and unit listings are not
  audited. What is stored in the record store:
  - Every refusal of a signed-in caller with a workspace assignment, and of an admin: one
    record each, whatever refused it, the per-caller rate limiter included.
  - Refusals of a signed-in caller with no assignment: one record each for the first 20 per
    caller and check in an hour on each API instance, then one summary record (action
    `refused`, the check as its decision) with `suppressed`, the number not stored one by
    one, and the hour it covers (`window_start`, `window_end`). The summary is written by the
    caller's next refusal after the hour, by the next sweep, or when the instance shuts down.
  - Refusals of callers who are not authenticated (no valid token), and of requests refused
    by the per-address limit before authentication: records only up to a budget, 30 a minute
    per API instance with each source limited to a fifth of it, counted in aggregate beyond
    that.
  - Every internal error (status 500) answered to a signed-in caller: a record with the
    decision `internal` (for a run request, its `run_start` record).

  Every refusal, stored or not, is a line in the host's logging service.
- **Why.** Anyone on the internet can send unauthenticated requests, and on the GCP host
  anyone with a Google account holds a valid token, so storing a record for each refusal of
  either would let them grow the record store, and the audit log copy with its own cap,
  without limit. Reads that change nothing would multiply the records without adding
  evidence.
- **Cost or risk.** A flood of unauthenticated requests is recorded as a count, not one record
  each, and so is a flood of refusals of one caller with no assignment beyond 20 an hour. The
  count of an hour is kept in the instance's memory until its summary is written: an instance
  that stops without shutting down loses it, and only the log lines show those refusals. The
  bound is per instance, so it grows with `api_max_instances`. Who polled a run's status is not
  recorded.
- **How to change it.** Not configurable.
- **Status.** Built, including the record of each caller's first read of a run's output (its
  result, or plan output on the event stream; two first reads at the same moment on different
  instances can each write one). Each record says what the request did (`action`). The
  deployment also keeps a copy of the audit log lines that a flood of other logs can't stop:
  on Azure a Log Analytics workspace of their own with its own cap, on GCP a log bucket of
  their own. Seen on real deployments of both hosts: the separate copy held the same audit
  lines as the main logs, and the Azure audit lines included first-read records
  ([validation-azure.md](validation-azure.md#logging-the-audit-workspace),
  [validation-gcp.md](validation-gcp.md#audit-log-copy-and-the-request-log-exclusion)).
  On Azure a line can be queried only 3 to 8 minutes after it is written. The cap on stored
  refusals of callers with no assignment was seen on a real GCP deployment on 2026-11-23
  ([validation-gcp.md](validation-gcp.md#refusals-of-a-signed-in-caller-with-no-assignment)).
  The record of every internal error and the order "first-read record, then output" have
  been tested against the in-memory host only, not yet on a real deployment.

### Reading a run needs a current assignment to its workspace

- **Default.** Every read of a run (its status, its event stream, its result, its place in
  `GET /v1/runs`, and the remote MCP tools `get_status` and `get_result`) is answered only
  to an admin, or to the caller that started the run while that caller is assigned to the
  run's workspace. Assignments are read again on every request, and an event stream that is
  already open reads them again every 30 seconds and closes, with nothing more sent, once
  its caller no longer qualifies. A refused read gets the same 404 as a run that does not
  exist, and is audited as a refusal. The rule is the assignment, not its operations: a
  caller whose operations in the workspace are narrowed still reads its runs there. It is
  the same for every caller type: for a GitHub Actions caller the assignment is its
  repository's `trusted_github_repositories` entry for the workspace, for a service caller
  or an Entra agent identity its `service_callers` entry, and a developer's local agent
  reads with the developer's assignments.
- **Why.** Before, a read checked only that the caller was the run's requester and was
  assigned to some workspace. A caller removed from one workspace but still assigned to
  another kept reading its runs in the first, including output those runs produced after the
  removal, until the output expired with retention. Removing someone from a workspace should
  stop what they can see there.
- **Cost or risk.** A caller removed from a workspace loses its own run history there, the
  plans it ran before the removal included, for as long as it stays removed; an admin can
  still read them, and assigning the caller again restores them. An open stream can deliver
  up to 30 seconds of output after the removal. Each open stream reads its caller's
  assignments once more every 30 seconds.
- **How to change it.** Not configurable.

### Drift checks need the repository's code

- **Default.** A drift check runs on code, never on state alone, and on a commit of the remote
  repository's default branch, never on a working tree. `iac drift` uploads the branch's
  latest commit and the platform records it per workspace, with its uploader, so a service or
  cloud agent with drift in the workspace can check it without a checkout. The latest
  recorded commit never moves backwards, and every result names the commit and who uploaded
  it.
- **Why.** A refresh-only plan still needs the configuration that says which state to read and
  how to configure each provider; see [spikes/refresh-only.md](spikes/refresh-only.md).
- **Cost or risk.** Someone has to upload the default branch for each workspace before an agent
  without a checkout can check it, and the recorded commit is as old as that upload: run
  `iac drift` on a schedule in a job with a checkout ([operations.md](operations.md#callers)).
  Anyone with drift in the workspace can record a commit, and others then check that code;
  the uploader is shown to them. A GitHub Actions caller records only the commit its token was
  issued for, and only from a workflow run on a branch (its token's `ref` is `refs/heads/...`)
  for an event other than a pull request's: a pull request's workflow can run code the default
  branch has never seen, so a pull request's or a tag's run checks the uploaded commit without
  recording it. Each workspace is assumed to take its code from one
  repository. A recorded commit other than the latest expires with run output. The unit
  listing of a recorded commit names only the units an upload named for the workspace; other
  workspaces' units are counted, never named (see the
  [known limits](#known-limits-found-on-real-deployments)). The recorded remote is never a
  path on the uploader's machine.
- **How to change it.** Not configurable.
- **Status.** Built, tested on the local harness, and run on real deployments of both hosts:
  refresh-only, full, and by revision, on the remote default branch's commit, and a service
  caller checking a recorded commit with no checkout
  ([validation-azure.md](validation-azure.md#cli-operations-against-the-sample-estate),
  [validation-gcp.md](validation-gcp.md#plans-drift-checks-units-generate)). A real GitHub
  Actions job was refused a drift check of a commit its token does not name, on both hosts;
  none has recorded a commit or run a drift check that succeeded. See also the
  [known limits](#known-limits-found-on-real-deployments).

## Source check

### Data sources that read stored content or secrets are refused

- **Default.** The source check refuses (rule `tf.data_content`) data sources whose purpose is
  to return the content of a stored object, a secret or stored value, or a credential made or
  decrypted with the runner's identity. For the providers in the default catalog, and for the
  AWS provider, which adopters often add:
  - Google: `google_storage_bucket_object_content`, `google_storage_bucket_object_contents`,
    `google_storage_bucket_object` (its schema carries the object's content),
    `google_secret_manager_secret_version`, `google_secret_manager_secret_version_access`,
    their `regional` forms, the four `google_parameter_manager_*parameter_version*` types,
    `google_composer_user_workloads_secret`, `google_iap_client`,
    `google_vmwareengine_nsx_credentials`, `google_vmwareengine_vcenter_credentials`,
    `google_kms_secret`, `google_kms_secret_asymmetric`, `google_client_config` (it returns
    the runner's access token), `google_service_account_access_token`,
    `google_service_account_id_token`, `google_service_account_jwt`,
    `google_storage_object_signed_url`, `google_runtimeconfig_variable`,
    `google_compute_instance_serial_port` (a VM's console output, where boot scripts often
    print secrets).
  - Azure: `azurerm_key_vault_secret`, `azurerm_key_vault_certificate_data`,
    `azurerm_key_vault_encrypted_value`, `azurerm_app_configuration_key`,
    `azurerm_app_configuration_keys`, `azurerm_storage_table_entity`,
    `azurerm_storage_table_entities`, `azurerm_function_app_host_keys`,
    `azurerm_source_control_token`, `azurerm_storage_account_sas`,
    `azurerm_storage_account_blob_container_sas`, `azurerm_eventhub_sas`, and the Automation
    account variables (`azurerm_automation_variable_bool`, `_datetime`, `_int`, `_object`,
    `_string`, and `azurerm_automation_variables`).
  - AWS: `aws_s3_object`, `aws_s3_bucket_object`, `aws_secretsmanager_secret_version`,
    `aws_ssm_parameter`, `aws_ssm_parameters_by_path`, `aws_kms_secrets`,
    `aws_ecr_authorization_token`, `aws_eks_cluster_auth`.

  `terraform_remote_state` and `data "external"` keep rules of their own and cannot be
  allowed.
- **Why.** A plan identity can read what refresh needs, which includes every state file of
  its workspace and often secret values. A data source that returns stored content puts it
  in plan output, and redaction recognizes only the secrets the runner loaded and what its
  scanner knows. Object content is not even marked sensitive.
- **Cost or risk.** Configurations that use one of these types are refused until it is
  allowed. Not listed: data sources that describe a resource and also carry its access keys
  (for example `azurerm_storage_account`, `azurerm_kubernetes_cluster`), because they fill
  those attributes only for an identity that may list keys, which a read-only plan identity
  may not, and refusing them would refuse most real configurations; and data sources that
  return names or metadata only (`azurerm_key_vault_secrets`, `azurerm_storage_blob`,
  `google_secret_manager_secrets`).
- **How to change it.** Name the type in `catalog.data_source_allowlist`. Every caller of
  every workspace can then use it, so allow it only when the content it reads is not secret
  to them.

### A count that could show a secret is refused

- **Default.** The source check refuses (rule `tf.sensitive_shape`) a `count` of a resource,
  data source, or module call that depends on a value that may be a secret, and a dynamic
  block whose number of blocks does. A value may be a secret when it comes from a resource
  (state), a data source, a module output, `self`, a variable declared `sensitive` or
  `ephemeral`, a variable the check cannot see declared, or a variable that a module call or a
  Terragrunt `inputs` entry sets from any of these or from a value the check cannot compute
  from the bundle (a dependency's outputs, `get_env`, an included or read configuration). The
  check follows the value through locals, conditionals, `for` expressions, splats, function
  calls, templates, JSON syntax, files that `generate` blocks write, and into local modules
  through their arguments; after `init` it does the same over the whole module tree, so a
  downloaded module's `count` is judged by what its caller passes. For a dynamic block only
  the number of elements matters: a tuple has as many elements as are written and an object
  as many keys, so `for_each = { NAME = aws_instance.x.id }` passes, while a `for` expression
  over a resource's attribute, a condition on one, or `toset` of one does not. Anything the
  check cannot follow is refused.
- **Why.** Redaction hides values but not how many instances or blocks a plan holds, and
  OpenTofu accepts a sensitive value in `count` and in a dynamic block's `for_each`. So
  `count = index(local.alphabet, substr(random_password.db.result, 0, 1))` showed the first
  character of a password as a number of instances, and a plan with one such resource per
  character showed all of it. Instance addresses and change counts stream while the plan
  runs, before any check of the finished plan could hold them back, so the code is refused
  before anything runs. OpenTofu itself refuses a sensitive value in a resource's or module's
  `for_each`, in `lifecycle` `enabled`, and in an import ID or target key, so the rule leaves
  those positions alone; a test with the real OpenTofu fails if that changes.
- **Cost or risk.** Configurations whose instance count follows data are refused, even when
  the data is not secret: `count = length(data.google_compute_zones.available.names)`,
  `count = length(aws_subnet.private)`, `count = var.vpc_id != null ? 1 : 0` in a module
  whose caller passes `module.vpc.id`, a dynamic block over a list a data source returns,
  and a `count` on a variable a Terragrunt input sets from a dependency's output. The check
  computes a Terragrunt input only from literals, the file's own locals, path functions, and
  files in the bundle, so an input read from `include.<name>.locals`, a
  `read_terragrunt_config` result, a feature flag, or a stack's `values` counts as possibly
  secret too, though it is not. A registry module that counts with a variable is refused when
  the caller passes such a value. Error text, and the progress of a plan that failed, are
  another channel, closed differently
  ([a failed plan shows only its static errors](#a-failed-plan-shows-only-its-static-errors)).
- **How to change it.** Not configurable. Use `for_each` instead of `count` for an
  instance per element of data (`for_each = toset(data.google_compute_zones.available.names)`):
  OpenTofu refuses a sensitive value there itself, so the rule allows it. Or compute the count
  from a variable or a literal (pass the list as an input).

### A copy a provider makes of a secret is refused

- **Default.** The source check refuses (rule `tf.unmarked_copy`) three ways to read a copy
  of a value that a provider made, in submitted, generated, and downloaded code:
  - a read of a `terraform_data`'s `output`, or of the whole resource (which holds it), in any
    expression: an output, a local, another resource's argument, a module argument, a `check`
    block. Its `input`, `id`, and `triggers_replace` may be read, and references that only name
    the resource (`depends_on`, `replace_triggered_by`, `moved`, `removed`, `import`) are
    allowed;
  - `data "null_data_source"`;
  - a `time_static` whose `rfc3339` may be a secret, judged as a `count` is
    ([a count that could show a secret is refused](#a-count-that-could-show-a-secret-is-refused)).

  Neither the catalog nor `data_source_allowlist` permits them.
- **Why.** OpenTofu marks a value sensitive where the provider's schema says so, where an
  argument's expression is sensitive, where the language computes it from a marked value, and,
  for a value read from state, at the paths the state recorded as sensitive. A value a
  provider computes is never marked, whatever it was computed from. `terraform_data` copies
  `input` to `output`, and every apply stores that copy unmarked; `null_data_source` copies its
  `inputs` to `outputs` during the plan; `time_static` computes `id`, `unix`, `year`, and the
  rest from `rfc3339` during the plan. So `upper(terraform_data.db.output.password)`, where
  `input.password` was a sensitive variable when applied, showed the password in plan text,
  and the same through `null_data_source` showed the workspace's credential in a plan with no
  state at all: OpenTofu does not ask for `sensitive = true` on such an output, and once a
  function has changed the value, exact-value scrubbing does not recognise it. This is
  `nonsensitive()`, which is refused, by another name.
- **Cost or risk.** Code that reads a `terraform_data`'s `output` cannot be planned here.
  Where its `input` is ignored (`ignore_changes`) or unchanged, `input` is the same value, with
  its sensitivity; where `input` changes, `output` is unknown in a plan anyway. A `time_static`
  set from a resource attribute or a module output is refused though the value is not secret.
  Other providers' computed attributes are not covered: see
  [the security model](security-model.md#residual-risks).
- **How to change it.** Not configurable. Read `terraform_data.<name>.input` in place of
  `output`; use `locals` in place of `null_data_source`; set a `time_static`'s `rfc3339` from a
  literal or a variable that is not sensitive, or leave it unset.

### A sensitive dependency output needs a sensitive variable

- **Default.** A Terragrunt unit that reads its dependencies' outputs from state must declare
  `sensitive = true` on every variable of its root module that an `inputs` entry sets from an
  output the dependency's state marks sensitive, however the entry gets it there: the output
  itself, a part of it (`dependency.db.outputs.creds.password`), a value computed from it
  (`upper(...)`, a template, a condition on it), all outputs at once
  (`inputs = dependency.db.outputs`, or `merge()` of that), or through a configuration read
  with `read_terragrunt_config` or an exposed `include` that has dependencies of its own. The
  runner checks this once Terragrunt has read the outputs, before the unit is initialised or
  planned, and again after the plan against the declarations in the plan data; a run that
  breaks it is denied with check `source_policy`, rule `tg.sensitive_input`. Where Terragrunt
  uses a value itself instead of passing it to OpenTofu (any `generate`, `remote_state`,
  `include`, `dependency`, `exclude`, or `feature` argument, `prevent_destroy`, a version
  constraint, or an input's name), the source check refuses anything that may carry a
  dependency's outputs (rule `tg.dependency_outputs`), and an `inputs` that sets dependency
  outputs must be written so the check can see which variable each one reaches: an object with
  literal names, `dependency.<name>.outputs`, or `merge()` of those. Every value of a sensitive
  output also joins the scrub set, and no error text of the unit's plan is shown
  ([a failed plan shows only its static errors](#a-failed-plan-shows-only-its-static-errors)).
- **Why.** Terragrunt passes a dependency's outputs to the unit as plain input variables, so the
  mark the dependency's state records is lost, and a unit that declared the receiving variable
  without `sensitive = true` and put it in an output had the value printed in clear, in plan
  text, the summary, the result, and the MCP result, transformed or not. Exact-value scrubbing
  did not help: such a value is not a secret the runner loaded, and a transformed one is
  recognised by no scrubber. A variable declared sensitive makes OpenTofu mask the value and
  everything computed from it, refuse it in an output not itself declared sensitive, and keep
  it out of its own error messages. Which outputs are sensitive is known only from state, so the
  source check cannot decide it; the runner learns it from the outputs Terragrunt reads, which
  pass through the runner's stand-in for OpenTofu. Terragrunt's own error text was a second
  channel: when it fails to evaluate an expression it quotes the value of every reference in
  it, and its function errors quote transformed values. A file a `generate` block writes or
  not, and which variable an input's name selects, showed a bit of an output each.
- **Cost or risk.** A unit that passes a sensitive output into a variable declared without
  `sensitive = true` is refused, even when it would not show it; so is one that maps outputs
  in a way the check cannot follow (a `for` expression over `dependency.<name>.outputs`, or
  `inputs = merge(local.common.inputs, { ... })` where `common` is read from a file that has
  dependency blocks of its own), and
  one that uses a value read with `read_terragrunt_config` from a file with dependency blocks
  in a `generate`, `remote_state`, or other Terragrunt setting. When such a unit fails after
  its static check, it shows one withheld line, like any unit. An
  output that its dependency does not mark sensitive is passed as it is: whether a value is a
  secret is that workspace's choice, and an output derived from a secret but not marked
  sensitive is shown like any other value. `can()` and `try()` in OpenTofu still show one
  bit each of a sensitive value ([security-model.md](security-model.md#residual-risks)).
- **How to change it.** Not configurable. Declare the variable `sensitive = true` (and mark
  sensitive any output that uses it), or pass an output that is not sensitive.

### A failed plan shows only its static errors

- **Default.** A unit's errors come in two tiers. Before the runner loads any credential,
  writes any state copy or credential file, or lets Terragrunt read a dependency's outputs, it
  checks every unit as `tofu validate` would: a Terragrunt unit is prepared with dependency
  outputs skipped and nothing the runner loaded in its environment, and what Terragrunt
  generated is source-checked; `tofu init -backend=false` installs the modules (which are
  source-checked) and the providers; `tofu validate -json` runs with no credential and no
  state. Its errors (a typo, an unsupported argument, a reference to something undeclared,
  `cidrhost("nope", 0)`) are shown in full, with file and line, and the unit is not planned.
  Any failure after that shows one line for the unit and nothing else:
  `unit "app": the plan failed after reading state and credentials; details are withheld
  because they can contain secret values.`, followed by what you can do. No diagnostic is
  shown, nor how many there were, nor any configuration a failed `generate` produced. Three
  things are still shown: the runner's own words for a time limit or a cancellation, and
  OpenTofu's "No value for required variable" for a plain OpenTofu root when it is the plan's
  only error. While a unit plans, its progress says only that it is planning (and, every 15
  seconds, for how long); the resource addresses, refresh count, and change counts of its plan
  are held until the plan ends, and shown only for a unit that succeeded. A finding in code
  Terragrunt prepared with the workspace's credentials or a dependency's outputs in reach
  denies the run without listing the findings. Every operation works this way: plans, both
  drift checks, and `generate`.
- **Why.** One failed plan could return a whole secret. OpenTofu quotes the argument of a
  failing function call even when it is sensitive (`cidrhost(random_password.db.result, 0)`
  answers "invalid CIDR address:" and the password; `parseint`, `lookup`, `timeadd`,
  `uuidv5`, and the other CIDR and time functions do the same, `jsondecode`, `urldecode`, and
  `formatdate` show a character or two, and `substr()` first gets past exact-value scrubbing).
  Providers echo their arguments, and Terragrunt quotes the values of an expression it fails
  to evaluate. A condition's message is fixed, but which conditions fail is not: 992
  preconditions of the form `substr(password, i, 1) != "c"` returned all 16 characters of a
  password in one plan, and so did postconditions, output preconditions, and variable
  validation in a child module. The progress a plan streams said the same: which resources
  were planned before it failed, which were refreshed (a resource that depends on a failed one
  is not), and the change counts. A plan that failed has no plan data, so the scrubber knew
  only the secrets the runner loaded. Validate needs none of what makes those errors secret:
  it treats every input variable as unknown, reads no state, and configures no provider, and
  it runs before any of it exists in the run. The alternatives were rejected. A source rule
  over functions that can fail and over conditions refused about 7% of this repository's own
  condition lines, and still would not cover providers or Terragrunt. Structured diagnostics
  without their text still show which sites failed. Scrubbing harder misses substrings,
  transformations, and which-condition channels. Rate limits bound nothing when one plan is
  enough.
- **Cost or risk.** Errors that only a plan can find are opaque to the caller: a 403 or other
  refusal from the cloud, a provider's error about live data, a precondition or a check that
  fails on real values, a function given a value from state that it cannot use, a Terragrunt
  input that fails on a real dependency output. The developer sees which unit failed and that it got past
  `validate`, and nothing else. A failed `generate` returns no configuration, though OpenTofu
  wrote one: which imports were generated before the plan failed could be chosen by a secret.
  The full text is kept nowhere: the runner does not log tool output (it would put secrets in
  the logs), so a platform admin who needs it runs the same plan with the workspace's access
  (the workspace's read identity and its credentials). Each unit also costs an `init` without
  a backend and a `validate` (a few seconds; more for a provider with a large schema, which
  `validate` loads), and a Terragrunt unit one more preparation. A Terragrunt unit that reads
  its dependencies' outputs from state but has `mock_outputs` not allowed for `plan` fails its
  static check, where Terragrunt refuses to use them: allow them for `plan` (or remove them). Modules are
  downloaded by the `init` without a backend, which has no credential either. Progress no
  longer shows resource addresses while a plan runs, only when it has ended. What is left is
  recorded in [security-model.md](security-model.md#residual-risks): one bit per unit per run
  (whether it failed), `can()` and `try()` on a plan that succeeds, and timing.
- **How to change it.** Not configurable. To see why a plan failed after `validate`, ask a
  platform admin to run it with the workspace's access, or reproduce the failure with your
  own access to an equivalent state.

### The source check never relies on where the bundle is

- **Default.** The check evaluates paths under a made-up root. A value computed from a path
  function (`get_repo_root()`, `get_terragrunt_dir()`, `find_in_parent_folders()`,
  `path.module`, and the rest) may be used as a path, joined, or wrapped in a string, but
  anything that inspects its text (a comparison, `substr`, `replace`, a map key, and so on)
  is treated as unknown. A conditional, or a `for` filter, whose condition is unknown has
  every arm checked; a value that can still not be computed is refused. A `generate` block's
  `contents` is checked whatever its `disable` says, and a `dependency` is skipped only when
  its `enabled` is false in every case. `get_original_terragrunt_dir()` is the directory of
  the unit Terragrunt runs in, also in files read with `read_terragrunt_config`. A function
  the check cannot evaluate exactly as OpenTofu and Terragrunt do (`replace` with a
  `/regex/`) is unknown too.
- **Why.** Real Terragrunt and OpenTofu see a different root. Code that could tell the two
  apart could show the check one program and run another.
- **Cost or risk.** Some configurations that would be safe are refused: a path function used
  in an environment variable name, a `generate` path, or a `data "http"` URL; a map lookup
  or comparison on a path; and an expression with more than 64 combinations of undecidable
  arms.
- **How to change it.** Not configurable. Write such values as literals or inputs.

### A parent-folder search that leaves the bundle is refused

- **Default.** `find_in_parent_folders(name, fallback)` has a known value only when the
  nearest match is a file inside the bundle. When nothing in the bundle matches, the call is
  refused where it is written, whatever the fallback is. A match that is a directory, or a
  directory holding both `terragrunt.hcl` and `terragrunt.hcl.json` when no name is given, is
  refused too.
- **Why.** Real Terragrunt keeps searching above the bundle, up to the file system root, and
  uses the fallback only if nothing is found anywhere. A name such as `etc/hosts` with a
  harmless fallback would pass a check that trusted the fallback, and then read a file of the
  runner into the plan's inputs.
- **Cost or risk.** The idiom of an optional parent file with a default
  (`find_in_parent_folders("env.hcl", "default.hcl")` where `env.hcl` may be absent) is
  refused, and so is a search that ends at a directory.
- **How to change it.** Not configurable. Commit the optional file, or name the file by a
  path inside the repository.

### A data source that runs a program is refused

- **Default.** `data "external"` and `data "local_command"` (the `hashicorp/local` provider,
  from 2.6.0) are refused in submitted and generated code. Neither an approved provider nor
  `catalog.data_source_allowlist` permits them.
- **Why.** Both run an executable while the configuration is evaluated, with the runner's
  environment.
- **Cost or risk.** Configurations that shell out during a plan cannot be planned here.
- **How to change it.** Not configurable.

### The state location is the same for every command

- **Default.** The location rule reads a unit's state location from `terragrunt render`; the
  runner then runs `init`, `plan`, `show` and `providers schema`, and Terragrunt evaluates the
  configuration again for each. So what chooses the state location may not depend on
  anything that differs between those commands: `get_terraform_command()`,
  `get_terraform_cli_args()`, the time (`timestamp()`, `plantimestamp()`), a random value
  (`uuid()`, `bcrypt()`), the environment (`get_env`, also for an allowlisted variable), or a
  dependency's outputs. The source check refuses such a value in a `remote_state` `config`
  argument, an `include` path, a `terraform.source`, and any setting of a `generate` block that
  writes a backend, following the file's own locals; a `generate` block that writes a backend
  must also have one value for its contents. Values read from other files (`include.<name>.locals`,
  `read_terragrunt_config`) are not followed. Whatever the configuration says, the runner then
  reads the backend OpenTofu recorded at `init` (`.terraform/terraform.tfstate`) in every
  working directory of the unit, before anything reads state, and denies the run with check
  `location_rule` unless it is exactly the approved location with no other setting. A
  dependency whose outputs are read from state is held to its own approved location the same
  way, for every command of the unit.
- **Why.** Otherwise a bundle could show the location rule one state location and have OpenTofu
  read another: `prefix = get_terraform_command() == "render" ? "mine/app" : "other/app"` was
  accepted by the source check, approved by the location rule, and initialised on the other
  prefix.
- **Cost or risk.** These functions can still be used anywhere else (inputs, generated files
  without a backend). A backend that legitimately depended on them, for example one that reads
  its bucket from `get_env`, is refused; write it as a literal. The runner's comparison is
  exact, and a selected OpenTofu workspace other than `default` is denied too.
- **How to change it.** Not configurable.

## Deployment

### Azure: the warm runner restarts in place

- **Default.** Off (`workspaces.<name>.warm_runner = false`). On, a workspace gets one
  Container App replica of its runner that serves one run and exits
  ([deploy-azure.md](deploy-azure.md#the-warm-runner)).
- **Why one run, then exit.** A run executes untrusted code; the next run must not see
  anything it left. Container Apps restarts an exited container in the same replica, so the
  isolation rests on what a restart renews. Measured on 2026-11-22: a new writable layer, a
  new `/dev/shm`, and a new System V IPC namespace; the kernel (the replica's sandbox) is the
  same. The runner checks the first three itself at start (a marker it writes in its
  writable layer, emptying and checking the IPC namespace and `/dev/shm`) and refuses to
  wait if any is not new.
- **Cost or risk.**
  - *Restart delay.* Container Apps treats every exit, including a clean one, as a crash:
    10 s before the first restart, doubling to 5 minutes, and back to 10 s once a container
    has run for 10 minutes. A warm runner that has waited 10 minutes or more is back 10 s
    after its run; runs a few minutes apart keep it away longer each time, and the job serves
    them meanwhile, with the job's start-up time.
  - *A stray job execution.* The job's scaler sees the same queue. If it polls in the second
    or two between a run's dispatch and the warm runner taking the message, it starts an
    execution that finds the queue empty and exits at once (no run, a few seconds of
    billing). None of 5 warm-served runs caused one in the measurement.
  - *A message is held, not taken, until the run is claimed.* The warm runner receives a
    message hidden for 30 seconds, creates the run's claim, and only then deletes the
    message. If the claim fails for any reason other than another runner having the run
    (after retrying for two minutes), or the instance stops before it claims, the message is not deleted:
    it is back on the queue when the 30 seconds end, and the job runs the run. After a failed
    claim the instance exits, so it does not take the same message again. The runner identity
    cannot change a message's visibility (Storage Queue Data Message Processor), so a run
    left this way starts up to 30 seconds later, plus the job's start-up time. A message that
    comes back after its run was claimed (its delete failed) finds the claim taken, and the
    runner that took it deletes it and runs nothing. A job execution of such a workspace
    handles its message the same way (hold, claim, then delete), so a job execution whose
    claim fails for another reason leaves the run for the next execution rather than losing
    it. A message whose claim keeps failing is dropped on its fifth delivery, and the API
    times the run out: each delivery starts a job execution, and the message would otherwise
    come back every 30 seconds until it expires an hour after dispatch. A job execution of a
    workspace without a warm runner deletes its message before it does anything else, which
    is what keeps its runs from executing twice.
  - *Time limit.* A job execution is stopped by its replica timeout; the warm runner has
    none, so the runner's own watchdog ends the process at the run's time limit plus 5
    minutes.
  - *A revision update cancels a run in progress.* Changing the image or a setting of a
    warm workspace (a `tofu apply` that touches its Container App) replaces the replica.
    The old one is signalled: a run it is executing stops, and its runner reports it as
    failed (the 600 s termination grace leaves time for that). If it is killed before it
    reports, the API times the run out like any run whose runner died. Apply such changes
    when no run is in progress; a job execution is not affected.
  - *Fixed cost:* about 23.65 USD a month per warm workspace at the idle rate, up to
    78.84 USD at the active rate ([cost.md](cost.md#optional-a-warm-runner)).
- **How to change it.** Leave it off and accept the job's start-up time, or turn it on for the
  workspaces where waiting matters.

### The sample estate is off

- **Default.** `deploy_sample_estate = false` on both hosts.
- **Why.** The sample estate creates a stand-in for your CI/CD's apply identity, which can write
  the sample state, and lets the deployer act as it. That is useful for a demonstration and
  for the conformance suite, and wrong in a deployment people depend on.
- **Cost or risk.** None by default. Turned on, it adds a few cents a month of state storage and
  logs, and an identity that can write state in the platform's account.
- **How to change it.** `deploy_sample_estate = true` in a scratch subscription or project.

### Images: placeholders until you choose release or your own

- **Default.** The roots deploy public placeholder images that deploy but do not plan, and
  `image_mirror = false`.
- **Why.** The first release is a pre-release whose images no real deployment has run yet,
  and on GCP Cloud Run cannot pull them from `ghcr.io` without the image mirror; see
  [releases.md](releases.md). The placeholders keep a first apply independent of both.
- **Cost or risk.** A deployment with placeholders runs no plans. Pulling a public image at run
  time depends on that registry staying up.
- **How to change it.** Set `images` to release digests or your own build. `image_mirror =
  true` keeps a copy in your account: on Azure a container registry with a fixed charge of
  about 5.07 USD a month; on GCP an Artifact Registry remote repository with no fixed charge,
  and the only way to run images from `ghcr.io` there.

### Azure: Key Vault purge protection is off on minimal

- **Default.** `key_vault_purge_protection` is unset (`null`), which means `false` on
  `minimal` and `true` on `hardened`.
- **Why.** So `destroy` leaves nothing behind and the names can be reused at once.
- **Cost or risk.** A deleted vault and its secrets can be purged before its retention period
  ends.
- **How to change it.** `key_vault_purge_protection = true`; a destroyed vault then stays
  soft-deleted for 90 days.

### The plan policy reports, it does not block

- **Default.** `plan_policy_bundle = { source = "starter", blocking = false }`.
- **Why.** A new deployment should not refuse plans because of a policy nobody has tuned.
- **Cost or risk.** A failing policy is shown with the plan but the run succeeds.
- **How to change it.** `blocking = true` denies the run when the policy fails.

### Your own plan policy: an archive in platform storage, pinned by its SHA-256

- **Default.** `source = "starter"`: the policy in the runner image. With
  `source = "archive"`, the root uploads the adopter's archive (a gzip-compressed tar of
  `.rego` files) to platform storage under one fixed key, `policy/plan-policy.tar.gz`,
  and every runner evaluates it instead of the starter policy.
- **Why.** Changing a policy should not need an image build, a registry, and a new image
  digest. The archive sits outside every workspace's prefix, so no workspace's run-data
  grant reaches it, and each runner identity gets a read of that one object only (Azure:
  a role with `blobs/read` alone and an ABAC condition naming the blob; GCP: the
  runner's `storage.objects.get`-only role on the bucket with an IAM condition naming the
  object). No identity gets a list or write on it except the deployer, which uploads it
  (on Azure through a role limited to that blob, since Owner holds no data action). The
  SHA-256 travels in each runner's settings, set by the same apply, and the runner
  refuses bytes that don't match before it unpacks anything, so an archive replaced
  outside the deployment, by anyone who can write platform storage, is never evaluated.
  The archive is treated as untrusted input although it comes from the deployment: the
  runner unpacks it with a submitted bundle's rules (no links, no escapes, size and entry
  limits) and accepts only directories and `.rego` files.
- **Cost or risk.** If the archive can't be used (it is missing, its digest doesn't
  match, or it can't be unpacked), with `blocking = true` every run fails until it is
  fixed (fail closed, as for a missing policy directory); with `blocking = false` runs go
  on and report the policy as skipped. During the apply that changes the archive, runs
  that see the old digest with the new object, or the reverse, are handled the same way.
  On the GCP hardened profile with `restrict_platform_storage`, the machine that applies
  must be in `storage_allowed_cidrs` to upload it. One archive serves every workspace;
  there is no per-workspace policy. Run on a real deployment of each host, blocking on
  both and advisory on Azure ([validation-gcp.md](validation-gcp.md#the-plan-policy-archive),
  [validation-azure.md](validation-azure.md#the-custom-plan-policy)).
- **How to change it.** `source = "starter"` (and no `archive`) removes the object, the
  grants, and the deployer's upload role. A policy in your own runner image is still
  possible with `source = "starter"`.

### GCP: project-wide changes

- **Default.** The GCP root removes Editor from the project's default compute service account
  (`deprivilege_default_service_accounts = true`) and manages the project's Data Access audit
  logs for Cloud Storage, Secret Manager, and Firestore.
- **Why.** The first is a well-known privilege escalation path; the second is the evidence that
  callers never read state.
- **Cost or risk.** Both apply to everything in the project. Destroy does not restore Editor,
  and it turns the audit logs off for the whole project.
- **How to change it.** `deprivilege_default_service_accounts = false`. Keep one deployment per
  project.

### GCP: the warm runner is a worker pool beside the job, not instead of it

- **Default.** `workspaces.<name>.warm_runner = false`. When on, one runner of the workspace
  waits in a Cloud Run worker pool and the API offers it each run through Pub/Sub
  ([deploy-gcp.md](deploy-gcp.md#the-warm-runner)).
- **Why.** The runner's first line otherwise comes a minute or more after the command,
  almost all of it Cloud Run starting the job. With the warm runner it came within seconds
  ([validation.md](validation.md#gcp-host)).
- **Cost or risk.**
  - A fixed charge of about 33 USD a month per workspace in us-central1 at the default size
    (worker pools have no free tier); see [cost.md](cost.md#gcp-warm-runner).
  - **The warm instance is smaller than the job by default** (1 vCPU and 1 GiB against
    2 vCPU and 4 GiB; `workspaces.<name>.warm_runner_size`). The instance is billed all
    month and the job only while it runs, so the job keeps room for large plans and the warm
    instance is sized to what a plan was measured to use (about 0.7 vCPU and 0.32 GiB at the
    peak, on the sample estate). The risk: a plan that needs more than 1 GiB is stopped on
    the warm instance and fails, where the job would have run it. A workspace with large
    provider sets or large states should raise the size, up to the job's (about 72 USD).
    The default size ran on a real hardened deployment on 2026-11-26, with the warm
    runner's conformance attacks.
  - **A job is started for every run, warm-served or not.** The API starts the job first and
    offers the run only once Cloud Run has accepted the execution, so a lost offer, a busy
    or absent instance, or a failed publish never loses a run: the job claims it. The price
    is one job execution per warm-served run, which starts, finds the claim taken, and exits
    0 after a few seconds, and an execution in the job's history for every run. Offering
    only, and starting the job when no warm instance answers, would need the API to wait
    and decide, which can lose or double a run.
  - **One run per instance relies on how Cloud Run restarts a worker pool's instance.**
    Measured on 2026-11-22: after every exit, with code 0, 1, 2, or 3, Cloud Run started a
    new instance (a new instance ID and a new sandbox, nothing left of the old one's
    filesystem, `/dev/shm`, or System V IPC objects) 2 to 3 seconds later. It never backs
    off and never gives up: an instance that exited at once was restarted about 20 times a
    minute for 15 minutes, and the worker pool stayed "Ready". So a misconfigured warm
    instance does not stop; it fills its logs with a few lines every few seconds and claims
    nothing, while the job runs every run. The runner checks freshness itself anyway (a reuse
    marker and empty IPC namespaces), so a platform change that restarted containers in place
    would make the instance refuse to start, not reuse a container.
  - **The run time limit is the runner's own.** A worker pool has no execution timeout, so
    the job's backstop timeout does not apply to the warm instance. The runner stops its
    tools at the run's time limit and a watchdog ends the process at the limit plus 5
    minutes; the API marks a run that never reports `timed_out` either way.
  - **Run IDs of a workspace are visible to that workspace's runner identity.** The plan
    identity may pull from its own warm subscription, so code running as that identity in one
    run could take offers of the workspace's other runs while it runs, learning their IDs (and
    leaving those runs to the job). With a run ID it could pre-create that run's claim or
    output chunks, the case described under
    [Output of a sibling run](#output-of-a-sibling-run-on-the-gcp-host): the run would not be
    executed, or would show output the runner did not produce. This stays inside the one
    workspace and its callers; the Azure host has the same property through the workspace's
    queue. It cannot reach another workspace's subscription, state, or runs.
  - Replacing the worker pool (a new image or setting) shuts the old instance down (Cloud Run
    logs "Shutting down user disabled instance"); a run it is executing at that moment would
    be stopped with it. Not yet seen with a run in flight.
- **How to change it.** Leave `warm_runner` off for workspaces where a minute's wait is
  acceptable; turn it on per workspace.

### GCP hardened profile: audit data is kept from destroy

- **Default.** On the hardened profile `hardened.protect_audit_data = true`: the Firestore
  record store (workspaces, assignments, runs, audit records) has delete protection on, the
  platform bucket (run inputs and output) has no `force_destroy`, and the audit log bucket
  has `deletion_policy = "PREVENT"`; and a marker resource with `prevent_destroy`
  (`modules/gcp-platform/audit_protection.tf`) makes OpenTofu and Terraform refuse, at plan
  time, any plan that would delete the marker or replace one of the three, so `destroy`
  deletes nothing. On the minimal profile none of this is set and one `destroy` removes
  everything.
- **Why.** On a deployment people depend on, the audit trail should not disappear with one
  command run in the wrong directory. Delete protection is enforced by Google, so it also
  stops a delete from the console or `gcloud`; the bucket without `force_destroy` cannot
  be deleted while it holds objects; `PREVENT` is the strongest refusal the provider has
  for a log bucket. The log bucket is deliberately **not locked**: a lock can never be
  undone, keeps the bucket until its last entry expires (up to `retention.audit_days`, at
  most 730 days), and forbids shortening the retention, yet it does not hold against the
  project's Owner, who can still stop the sink or delete the project. Everything chosen
  here can be turned off by the people who run the deployment, and nothing else.
- **Why the marker.** The three resource settings refuse each delete only when its turn
  comes. On a real deployment (2026-11-24) a plain `destroy` with them alone deleted
  everything else first and then stopped, leaving a platform with no API, jobs, proxy or
  identities around the kept data, which an `apply` had to rebuild before it could be
  destroyed properly. The marker refuses the whole plan instead, as the Azure root's
  `prevent_destroy` locks do.
- **Cost or risk.** Removing a hardened deployment takes three steps: remove the marker from
  state (`tofu state rm`), set `protect_audit_data = false` and apply, then destroy
  ([deploy-gcp.md](deploy-gcp.md#destroy)). It needs Google provider 7.33 or later, which
  added `deletion_policy` to log buckets. Run on a real deployment on 2026-11-24
  ([validation-gcp.md](validation-gcp.md#hardened-profile-with-the-warm-runner-2026-11-24)).
- **How to change it.** `hardened.protect_audit_data = false`. To lock the audit log bucket
  as well, once and for good: `gcloud logging buckets update <name>-audit-<hex>
  --location=global --locked --project <project>`; the root then can't shorten its retention
  or delete it until its entries have expired.

### GCP: the API's request logs are kept out of the default bucket

- **Default.** `exclude_api_request_logs = true`: an exclusion keeps Cloud Run's request log
  entries for the API with a status below 500 out of `_Default`.
- **Why.** Anyone on the internet can make the API log a request, and Cloud Logging has no
  ingestion cap a project can set. The API writes its own request line, and an audit line
  for each audited request, so the platform loses nothing it needs.
- **Cost or risk.** Cloud Run's own record of a refused or successful request (latency,
  user agent, size) is not stored. Server errors are kept, and the exclusion can't match an
  audit line, which also goes to its own bucket.
- **How to change it.** `exclude_api_request_logs = false`.

### GCP: at most five API instances

- **Default.** `api_max_instances = 5` (1 to 30).
- **Why.** It bounds what a flood of requests can cost: each instance is billed while it
  serves, and the API scales from zero.
- **Cost or risk.** The per-caller request limit is held per instance, so the effective
  limit is up to five times `rate_limits.requests_per_minute`; under heavy legitimate load
  requests queue or are refused by Cloud Run beyond 5 instances of 80 concurrent requests.
- **How to change it.** Raise or lower `api_max_instances`.

### GCP: no log ingestion cap and no budget

- **Default.** `log_daily_cap_gb` must stay at 1 and `budget` must stay `null` on GCP; the
  root refuses anything else.
- **Why.** Cloud Logging has no ingestion cap a project can set, and a budget needs
  billing-account rights, which the root never asks for (constitution Principle VI).
  Accepting the settings and ignoring them would claim a control that does not exist.
- **Cost or risk.** Nothing stops spend automatically. The request-log exclusion above is
  what the project can do; past the free 50 GiB a month, ingestion is 0.50 USD per GiB.
- **How to change it.** Create a budget with alerts in Cloud Billing, scoped to the
  project; watch the project's log ingestion metric.

### GCP: a run time limit of 30 minutes

- **Default.** `workspaces.<name>.run_timeout_minutes = 30` (5 to 120; at most 60 for a
  workspace with `azurerm` state). The runner and the API enforce it; the Cloud Run job's
  own timeout is the limit plus 5 minutes, as a backstop.
- **Why.** Long enough for a large plan, short enough that a stuck run frees its caller's
  concurrency slot within the hour. The job timeout is only a backstop because an execution
  override can change it.
- **Cost or risk.** A unit that takes longer fails with `timed_out`; a run that hangs is
  billed for up to 35 minutes of 2 vCPU and 4 GiB.
- **How to change it.** Set `run_timeout_minutes` per workspace.

### GCP: the sweep runs every 15 minutes

- **Default.** A Cloud Scheduler job calls the API's sweep every 15 minutes
  (`sweep_interval_minutes` in `modules/gcp-platform`, not a root variable).
- **Why.** The API scales to zero, so without a trigger a run nobody read would never be
  finished and old records never pruned. Cloud Scheduler charges per job, not per call
  (three jobs a month free per billing account), so the interval only sets how late an
  unread run is finished and how often the API wakes: about 96 times a day, for a few
  seconds each.
- **Cost or risk.** A run whose runner died is marked `timed_out` up to 15 minutes after
  its limit and grace period have passed, unless an API instance is alive (it sweeps every
  minute).
- **How to change it.** Change `sweep_interval_minutes` in the module call (a divisor of 60).

### GCP: run output kept 30 days, audit 365 days

- **Default.** `retention = { output_days = 30, audit_days = 365 }`. A bucket lifecycle rule
  deletes uploads, run inputs, and output after `output_days`, the API prunes run records
  after it, and audit records and the audit log bucket keep `audit_days` (30 to 730).
- **Why.** A month of output covers reviewing and re-reading a change; a year of audit is a
  common minimum for access records. The audit log bucket's extra retention costs about
  0.01 USD per GiB a month past 30 days, which at a few MB a day is under a cent.
- **Cost or risk.** Output older than 30 days is gone; `_Default` keeps its own copy of
  the API's lines for 30 days only.
- **How to change it.** Set `retention`.

### GCP: a two-minute wait for IAM grants

- **Default.** The apply waits 120 seconds after the API's grants before creating the API
  service, and 120 seconds after each workspace's grants (`iam_propagation_seconds` in
  `modules/gcp-platform` and `modules/gcp-workspace`, not a root variable).
- **Why.** IAM grants take a minute or two to apply everywhere. Without the wait the API
  answered 500 (Firestore `PermissionDenied`) for a minute or two after a fresh apply, and a
  run started at once could not read its inputs. Two minutes was enough on real deployments.
- **Cost or risk.** About four minutes of every fresh apply is waiting (the workspaces wait
  in parallel). A replaced grant waits again.
- **How to change it.** Pass a different `iam_propagation_seconds` to the modules; 0 turns
  the wait off.

### GCP: the Owner preflight looks for a direct binding

- **Default.** `preflight_owner_via_group = false`: the preflight refuses the plan unless
  the deployer's own email holds `roles/owner` on the project without a condition (and, with
  `hardened.restrict_platform_storage`, `roles/storage.admin`).
- **Why.** A missing right then fails at plan time with its name, instead of halfway
  through an apply.
- **Cost or risk.** The preflight cannot see a role held through a group, so a deployer who
  is an Owner through a group is refused until they say so.
- **How to change it.** `preflight_owner_via_group = true` skips the direct-binding checks.

### GCP: the default catalog approves seven providers

- **Default.** `catalog.providers` is the runner image's provider mirror:
  `hashicorp/azurerm`, `azuread`, `google`, `random`, `null`, `time`, and `http`.
- **Why.** A provider the runner cannot install would fail every plan that used it, and one
  it can install but the catalog refused would be useless; a test keeps the default and the
  mirror equal. `azurerm` and `azuread` are there because a GCP host can plan Azure state
  (hardened profile with `azure_state`). `http` is approved as a provider, but a
  `data "http"` source is refused unless its host is in `catalog.data_http_hosts` (empty by
  default), and on the minimal profile a runner reaches Google APIs only.
- **Cost or risk.** Every listed provider runs as the workspace's identity during a plan.
  `random`, `null`, `time`, and `http` need no credential; `azurerm` and `azuread` can sign
  in only in a workspace with `azurerm` state, through the platform's federation.
- **How to change it.** Set `catalog.providers` to a subset. Adding a provider needs a runner
  image whose mirror has it.

## Azure host defaults

Defaults of `deploy/azure` and its modules that the entries above don't cover. Prices are
East US list prices (Azure retail prices API), computed, not read from a bill.

### Azure: a read scope that contains the platform gets Reader without platform data

- **Default.** A workspace's `read_scopes` get built-in Reader, except: a scope that is the
  platform's resource group is refused at plan time, and a scope that contains it (the
  platform's subscription, the usual case when everything is in one subscription) gets a
  custom role, `<name>-plan-scoped-reader-<workspace>-<suffix>`, instead. The role is
  defined at that subscription (nothing above it) with `Actions = */read` and these
  `NotActions`: `Microsoft.OperationalInsights/workspaces/query/*`, `.../search/*`,
  `.../sharedKeys/*`, `.../listKeys/*`, `.../features/*`; `Microsoft.Insights/logs/*`;
  `Microsoft.Logic/workflows/runs/*` and `.../triggers/histories/*`;
  `Microsoft.App/jobs/execution/*`, `.../executions/*`, and the `detectors/*` of jobs,
  container apps, and managed environments. Both Log Analytics workspaces also set
  `allow_resource_only_permissions = false`.
- **Why.** In the platform's resource group several `/read` actions read data, not
  configuration: a Log Analytics query (`workspaces/query/read`) returns every workspace's
  runner logs and the audit copy; `listKeys/read` and `sharedKeys/read` return the workspaces'
  keys; `Microsoft.Insights/logs/*/read` reads the same logs through the environment's own
  scope; a Logic App's run history holds the sweep's inputs and outputs and links to their
  content; and Container Apps job executions and detectors show other runs' executions and
  diagnostics. Built-in Reader on the subscription would give a plan identity all of it, and
  so the code of any developer of any workspace. Removing the actions keeps Reader's reach for
  refresh everywhere else.
- **Cost or risk.** `NotActions` subtract from this one role; they are not a deny. A role
  granted to the identity some other way with one of those actions gives it back; the module
  grants none, and refuses `extra_read_actions` that match one on such a scope. The identity
  still reads every resource's settings in the subscription, the platform's included (names,
  the API's environment, which holds no secret), every role assignment with its scope and
  ABAC condition (so other workspaces' state locations), and the activity log. An adopter's
  own Log Analytics workspaces, Logic Apps, and Container Apps jobs in that subscription lose
  the same reads, which a refresh does not need. Azure adds operations over time; one added
  under another path would need adding here. Run on a real deployment on 2026-11-24, where
  the conformance suite's 13 attempts on such a scope all held
  ([validation-azure.md](validation-azure.md#run-of-2026-11-24-hardened-profile)).
- **How to change it.** Use narrower read scopes (resource groups other than the platform's,
  or another subscription), which get plain Reader. The list is
  `local.platform_data_actions` in `modules/azure-workspace/main.tf`.

### Azure: state in another subscription is granted by that subscription's owner

- **Default.** A state location without `subscription_id`, or with the platform's own, is
  granted by the platform root, as before. A location whose `subscription_id` names another
  subscription gets no grant from the platform root; the state subscription's owner applies
  `deploy/crosssub/azure-state` there with the platform root's `workspace_identities` and
  `crosssub_inputs` outputs.
- **Why.** The platform is meant to live in a dedicated subscription, and the state it plans
  lives in workload subscriptions. Granting from the platform root would need its deployer
  to hold role-assignment rights in every such subscription, or rights above them
  (management group), which the constitution rules out for the default deploy. Splitting the
  grant keeps each apply inside one subscription: the platform's deployer needs nothing in
  the state subscription, and the state owner needs nothing in the platform's. Both roots
  take the role and the ABAC condition from one module (`modules/azure-state-read`), so a
  plan identity holds the same grant (Storage Blob Data Reader; reads and lists under its
  prefix; no write, delete, or lease) wherever its state is. The runner and the Plan API need
  no change: a state location is matched by account, container, and prefix, and a storage
  account name is unique across Azure.
- **Cost or risk.** Two applies by two people. If the state owner does not apply the root, or
  applies it with other locations than the platform registered, runs that read that state
  fail with an authorization error, or a grant goes unused; neither widens access. The
  cross-subscription root refuses overlapping locations across workspaces, a workspace with
  no identity, the platform's own subscription, and a provider signed in to another tenant
  or subscription. All subscriptions must be in the platform's tenant. **Not tested on a real
  deployment:** the tenant this platform is tested in has a single subscription, so only the
  offline tests exist; whether Azure enforces the condition identically across
  subscriptions, and whether the azurerm backend reads that state with the runner's
  identity, have not been run.
- **How to change it.** Keep state in the platform's subscription (no `subscription_id`), or
  deploy the platform into the subscription that holds the state.

### Azure: one proxy hop on both profiles

- **Default.** The API gets `SPECPLAN_TRUSTED_PROXY_HOPS=1` on both profiles
  ([the client address](#the-client-address-comes-from-a-set-number-of-proxy-hops)).
- **Why.** The only proxy that appends to `X-Forwarded-For` is the Container Apps ingress
  (Envoy), which appends the client's address as the rightmost entry. On the hardened profile
  the environment's public ingress also passes the Standard Load Balancer Azure puts in the
  environment's managed resource group, but a load balancer forwards packets at layer 4 and
  never reads or writes HTTP headers, so it adds no entry. The hardened profile adds no
  gateway in front of the API.
- **Cost or risk.** If the ingress ever wrote more than one entry, or a client's address
  reached the API some other way, every client would share one per-address limit or a client
  could choose its own. On real deployments of both profiles (2026-11-23 and 2026-11-24) two
  clients got separate limits, and a forged `X-Forwarded-For` was limited on the client's
  real address ([validation-azure.md](validation-azure.md#plan-api)).
- **How to change it.** Not a root setting. Behind your own Front Door or Application
  Gateway, set `trusted_proxy_hops` in `modules/azure-platform` to 2.

### Azure hardened profile: the proxy size is checked against quota

- **Default.** On the hardened profile the preflight reads the region's VM sizes (the
  Resource SKUs list) and the subscription's Compute usages, and refuses a
  `hardened.proxy_vm_size` that is not offered to the subscription there, or whose family or
  the region's total has fewer free vCPUs than it needs. The refusal names the family, how to
  ask for quota, and the cheapest of a fixed list of sizes the proxy runs on that is offered
  and has quota, with its monthly list price and the profile's resulting idle cost.
- **Why.** A new subscription may have no quota for any burstable family (self-service
  requests for 2 vCPUs of each burstable v2 family in East US were refused on the project's
  test subscription on 2026-11-22). Without the check, the apply fails at the VM after most
  of the platform exists.
- **Cost or risk.** Two read-only calls per plan on hardened. The prices in the message are
  East US's. Every non-burstable fallback takes the profile to about 55 USD a month, above
  the 50 USD idle target ([cost.md](cost.md#azure-hardened-profile)).
- **How to change it.** Ask for quota, or set the size the message names.

### Azure hardened profile: audit data is locked against deletion

- **Default.** On `hardened`, the audit Log Analytics workspace and the `records` table
  (audit records live there with the registry and run records) each get a `CanNotDelete`
  management lock that Terraform keeps with `prevent_destroy`, and the provider leaves a
  destroyed Log Analytics workspace soft-deleted for 14 days instead of deleting it at once.
  On `minimal` there is no lock and workspaces are deleted at once.
- **Why.** On the hardened profile audit data should outlive a mistaken `destroy`, a deleted
  resource group, or a workspace replaced by a changed setting. Azure locks are what Azure
  offers for this; `prevent_destroy` makes Terraform refuse the whole plan before deleting
  anything, rather than fail halfway at the lock. The storage account itself is not locked: a
  lock is inherited by child resources, and removing a workspace deletes its queue through
  Azure Resource Manager, which a lock on the account would refuse. The lock on the table is
  enough to keep the resource group from being deleted.
- **Cost or risk.** None in money. `destroy`, a change to minimal, and anything that would
  replace the audit workspace or the table are refused until someone removes the locks on
  purpose ([deploy-azure.md](deploy-azure.md#destroy)). An Owner can still delete the storage
  account directly; Azure can recover a deleted account for 14 days. Locks cover the control
  plane: the API's own pruning of old records works as before. Table Storage has no soft
  delete, so a deleted table is gone. Run on a real deployment on 2026-11-24: the locks
  refused the deletes and `destroy`, and the guide's steps removed them
  ([validation-azure.md](validation-azure.md#destroy-under-test-2026-11-24)).
- **How to change it.** Not configurable per profile. To destroy, remove the locks from state
  and from Azure first ([deploy-azure.md](deploy-azure.md#destroy)).

### Azure: run output stays recoverable 7 days past retention

- **Default.** Platform storage keeps deleted blobs and containers for 7 days (blob and
  container soft delete). The lifecycle rule deletes run inputs, run output, and uploads
  `retention.output_days` after they were written; for 7 more days they are soft-deleted, not
  gone.
- **Why.** A blob deleted by mistake, or by an identity that should not have, can be
  restored.
- **Cost or risk.** Run output can be recovered for `output_days` plus 7 days, by an identity
  with a data role that may undelete blobs on the `platform` container (the API's identity
  holds Storage Blob Data Contributor there; an admin would need such a role). Runners can't:
  they may not list or write. Storage for the extra 7 days, cents.
- **How to change it.** Not a root setting: `delete_retention_policy` and
  `container_delete_retention_policy` in `modules/azure-platform/storage.tf` (1 to 365 days),
  or remove them.

### Azure: log ingestion is capped at 1 GB a day per workspace

- **Default.** `log_daily_cap_gb = 1` (the platform workspace `log-<name>`) and
  `audit_log_daily_cap_gb = 1` (the audit workspace `log-<name>-audit`).
- **Why.** A noisy run, or anyone on the internet making the API log refusals, can't run up
  the log bill: 2.30 USD per GB after the free 5 GB a month.
- **Cost or risk.** When a workspace reaches its cap, Azure drops everything sent to it for
  the rest of the day, until the workspace's daily reset; dropped data is not kept anywhere.
  In the platform workspace that is the runners' and the API's console and system logs and
  the storage and Key Vault access logs. In the audit workspace it is the copy of the audit
  lines; the audit records in the `records` table are not affected. The audit workspace keeps
  only audit lines, so only requests to the API can fill it.
- **How to change it.** Raise either variable.

### Azure: platform logs are kept 30 days

- **Default.** `log-<name>` keeps logs 30 days. The audit workspace keeps
  `retention.audit_days`.
- **Why.** Log Analytics includes 31 days of retention in the ingestion price; console and
  access logs are for operations, not the audit trail.
- **Cost or risk.** Runner and API console logs and access logs older than 30 days are gone.
- **How to change it.** Not a root setting: `retention_in_days` of the platform workspace in
  `modules/azure-platform/monitoring.tf`; past 31 days it costs 0.10 USD per GB a month.

### Azure: no budget by default

- **Default.** `budget = null`.
- **Why.** A budget needs an amount and alert addresses only the adopter can choose, and an
  Azure budget only alerts; it stops nothing.
- **Cost or risk.** No alert when the subscription's spend rises.
- **How to change it.** `budget = { monthly_amount, alert_emails }`: alerts at 80 % of actual
  and 100 % of forecast spend.

### Azure: at most 5 API replicas

- **Default.** `api_max_instances = 5`; the API scales from 0.
- **Why.** It bounds what a flood of requests costs: at most five replicas of 0.5 vCPU and
  1 GiB, about 0.27 USD an hour all busy.
- **Cost or risk.** Per-caller request limits are counted per replica, so a caller can make
  up to five times `requests_per_minute`; under heavier load, requests wait.
- **How to change it.** `api_max_instances`, 1 to 30.

### Azure: runs time out after 30 minutes

- **Default.** `run_timeout_minutes = 30` per workspace; the runner job's replica timeout is
  that plus 5 minutes.
- **Why.** Long enough for a large plan; a stuck run can't hold a runner for long. One run at
  the timeout costs about 0.06 USD (1 vCPU and 2 GiB, active).
- **Cost or risk.** A plan that needs longer fails with a timeout.
- **How to change it.** `run_timeout_minutes`, 5 to 120, per workspace.

### Azure: the job scaler polls every 15 seconds, the sweep runs every 15 minutes

- **Default.** Each workspace's runner job checks its queue every 15 seconds; the sweep Logic
  App calls the API every 15 minutes.
- **Why.** 15 seconds keeps a run's wait for its runner short at about 0.07 USD a month of
  queue transactions per workspace; the sweep finishes runs nobody read and prunes old
  records for about 0.05 USD a month, and the API also sweeps every minute while a replica is
  up.
- **Cost or risk.** A run can wait up to 15 seconds before its runner starts (plus the
  container's start); a run nobody read is finished, and retention applied, up to 15 minutes
  late.
- **How to change it.** Not root settings: `polling_interval_seconds` in
  `modules/azure-workspace` and `sweep_interval_minutes` (1 to 60) in `modules/azure-platform`.

### Azure: platform storage is locally redundant

- **Default.** The platform storage account is `Standard_LRS`.
- **Why.** The cheapest; it holds run inputs and output kept `retention.output_days`, the
  registry, which the deployment rewrites, and run and audit records.
- **Cost or risk.** LRS keeps three copies in one datacenter. A datacenter-wide loss could
  lose run and audit records; the audit copy in Log Analytics is in the same region.
- **How to change it.** Not a root setting: `account_replication_type` in
  `modules/azure-platform/storage.tf` (for example `ZRS`, about 25 % more for storage that
  costs cents). Check Azure's documentation first: some changes of redundancy are a
  conversion Azure performs, others replace the account.

### Azure minimal profile: platform endpoints are public

- **Default.** On `minimal`, the platform storage account, the Key Vault, and the API accept
  connections from any network. Storage and the vault accept Entra ID identities only (no
  account keys, no shared access signatures, role-based vault); the API checks every token.
- **Why.** Restricting their networks needs a custom network, which carries a fixed monthly
  charge ([the hardened profile](#azure-hardened-profile-a-proxy-vm-not-a-firewall-product)).
- **Cost or risk.** Anyone can reach the endpoints and learn the names; doing anything needs
  an Entra identity with a role.
- **How to change it.** `profile = "hardened"`; `api_allowed_cidrs` limits the API's clients
  on either profile.

### Azure: Key Vault soft delete is 7 days on minimal

- **Default.** On `minimal` the vault keeps deleted secrets 7 days (the shortest Azure allows)
  and the root purges the vault on `destroy`; with purge protection (the hardened default) it
  keeps them 90 days and can't be purged early.
- **Why.** So a minimal deployment can be destroyed and its names reused at once.
- **Cost or risk.** On minimal a deleted secret, or the whole vault after `destroy`, is gone
  for good within 7 days or at once.
- **How to change it.** `key_vault_purge_protection = true`
  ([purge protection](#azure-key-vault-purge-protection-is-off-on-minimal)).

### Azure: run output 30 days, audit a year

- **Default.** `retention = { output_days = 30, audit_days = 365 }`.
- **Why.** Run output is read soon after the run; an audit trail is commonly kept a year. A
  Log Analytics workspace keeps 30 to 730 days, which bounds `audit_days`.
- **Cost or risk.** A run's output can't be fetched after 30 days (it stays recoverable 7 more
  days, [above](#azure-run-output-stays-recoverable-7-days-past-retention)). A year of audit
  lines costs cents a month.
- **How to change it.** `retention`.

### Azure: seven providers are approved by default

- **Default.** `catalog.providers` is `hashicorp/azurerm`, `hashicorp/azuread`,
  `hashicorp/google`, `hashicorp/random`, `hashicorp/null`, `hashicorp/time`, and
  `hashicorp/http`: the providers in the runner image's mirror.
- **Why.** A configuration that names a provider the image does not carry can't plan, so the
  catalog matches the image. `google` lets the Azure host plan units whose state is in GCP.
  `http` is there because configurations often declare it; a `data "http"` source is still
  refused unless its host is in `catalog.data_http_hosts`, which is empty by default.
- **Cost or risk.** Each approved provider is code that runs in the runner with the plan
  identity's token. On the minimal profile runner egress is not restricted.
- **How to change it.** `catalog.providers`, kept in step with the image's mirror
  ([operations.md](operations.md#providers)).

## Accepted exceptions on the GCP minimal profile

A deployment into one GCP project, with no organization and no billing-account rights, can't
meet four requirements in full. Each is accepted; the specification records them against the
requirements they touch, and the conformance run ([validation-gcp.md](validation-gcp.md))
reports the HMAC and token ones as documented exceptions.

| Requirement | What happens on GCP | Why | What limits it, or what you can do |
|---|---|---|---|
| FR-016, FR-044: runners reach only allowlisted destinations | Every Google API is reachable and no other host: Google providers only, and data could be copied to a bucket in another project | Closing it needs VPC Service Controls (organization level) or a paid proxy above the cost limit | The source check, mirror-only providers, and the identity's read-only rights in its own workspace. See [Read this first](#read-this-first-on-gcp-runners-can-reach-every-google-api) |
| FR-052: platform storage accepts identity-based access only | Cloud Storage accepts HMAC-signed requests (its shared key) | Only the organization policy `storage.restrictAuthTypes` can refuse them | Adopter step, with an organization: set that policy. An HMAC key belongs to one service account and is authorized by its IAM; the deployment creates none, and the permission check fails if a platform identity has one |
| FR-057: only assigned users can obtain a token | Google issues ID tokens to any identity | Restricting sign-in needs an organization | Harmless: the API checks audience and assignment |
| FR-056: a spending budget and a log ingestion cap | No budget alert is created, and no ingestion cap exists at project level | A budget needs billing-account permission; Cloud Logging has no ingestion cap a project can set | Adopter step: create a budget in Cloud Billing, scoped to the project. What the deployment does instead of a cap: Cloud Run's request logs of the API (below status 500) are kept out of the default bucket (`exclude_api_request_logs`), and audit lines go to a log bucket of their own |

On Azure the minimal profile's egress exception above is the only documented exception
([validation-azure.md](validation-azure.md)); the hardened profile has none in the conformance
report, and its limits are listed under
[Network and exposure](#azure-hardened-profile-what-the-allowlist-cannot-see) and
[accepted limits of the hardened profiles](#accepted-limits-of-the-hardened-profiles).

### Output of a sibling run on the GCP host

Within one workspace, the runner's right to create output chunks covers every run of that
workspace, not just its own: Cloud Run jobs receive the run ID as an execution override, which
an IAM condition cannot see, so a runner compromised by submitted code could pre-create the
output of another run of the same workspace if it knew that run's ID. Run IDs carry 80 random
bits and a runner can neither list objects nor read run records or job executions, so this
needs a leaked run ID, or, for a workspace whose warm runner is on, an offer the runner
identity pulled from its own warm subscription
([the warm runner](#gcp-the-warm-runner-is-a-worker-pool-beside-the-job-not-instead-of-it)). Closing it fully needs per-run credentials: a short-lived credential
scoped to one run's prefix, issued at dispatch (for example upload URLs signed by the API).
The owner accepted this limit for this platform on 2026-11-22 and named per-run credentials
as what an enterprise deployment should use ([how](#how-these-decisions-were-made)). The
boundary between workspaces is not affected.

Per-run credentials are a design, not built. On GCP the API would issue a downscoped access
token (a Credential Access Boundary limited to the run's `out/` prefix) or signed URLs, and
pass it as a second environment override of the job execution. On Azure it would issue a
user delegation SAS with create permission only, which needs the right to request a user
delegation key for the API's identity, and a way to hand it to one execution that the
workspace's shared queue does not give. On both hosts the plan identity's standing create
role on platform storage is then removed. What each host needs, and what is still unchecked,
is in [deploy-production.md](deploy-production.md#runner-output-and-per-run-credentials).

On Azure the same holds, with two differences. A run ID is easier to come by there: the
runner's identity can receive messages from its own workspace's dispatch queue, and each
message names a queued run. And there is one more path, which is closed: Azure's create action
(`blobs/add/action`) also authorizes Append Block, so a runner could have created an append
blob and kept appending to it, changing an object that already exists. The runner's condition
allows the create action only as the `Blob.Write.WithTagHeaders` suboperation, which Azure
documents for Put Blob, Put Block List, and Copy Blob; on a real deployment that let every
runner write through and refused Append Block
([validation-azure.md](validation-azure.md#run-of-2026-11-23)).

## Accepted limits of the hardened profiles

The hardened profiles narrow runner egress, but two paths stay open on them. Both are
accepted limits of the platform as built (decided on 2026-11-22,
[how](#how-these-decisions-were-made)); each is closed only by something the platform does
not deploy, named below.

- **Azure hardened: the Storage and Key Vault service endpoints bypass the proxy.** The
  environment's subnet has service endpoints for Storage and Key Vault, so a runner reaches any
  storage account or key vault in the region directly, without passing the proxy's
  allowlist. Code that got past the source check and held another account's key, SAS, or
  Entra credentials could write there. The service endpoints are what let the platform's own
  storage and vault firewalls admit the subnet. **Closed only by** private endpoints for
  storage and Key Vault instead of service endpoints, about 22 USD a month for three, which the
  root does not create ([what the allowlist cannot see](#azure-hardened-profile-what-the-allowlist-cannot-see)).
- **GCP hardened: runners still reach every Google API, and Secret Manager and Firestore have
  no network control.** The hardened profile adds a proxy for non-Google names, but Google APIs
  stay reachable on the shared private path exactly as on the minimal profile, so code that got
  past the source check could still copy what its identity can read to a bucket in another
  project ([read this first](#read-this-first-on-gcp-runners-can-reach-every-google-api)).
  Secret Manager and Firestore have no network control a project without an organization can
  set, so they stay reachable from anywhere by the identities IAM allows. **Closed only by**
  an organization with VPC Service Controls around the project; the conformance suite reports
  platform storage (with its filter off) and Secret Manager from outside the network as
  documented exceptions (`TestGCPHardenedProfile`).

## Known limits found on real deployments

The validation runs on real deployments of 2026-11-21 and 2026-11-22
([validation-azure.md](validation-azure.md), [validation-gcp.md](validation-gcp.md)) found
these. None breaks a guarantee; each is how the
platform behaves today.

- **A recorded commit's unit listing shows only units an upload named for the workspace.**
  The validation runs found that a caller with `drift` in one workspace could list the unit
  directory names of every workspace in the same recorded commit. That is fixed: `iac units
  --revision`, `GET /v1/units`, and the remote `list_units` now return only the workspace's
  own units, and a run that skips other workspaces' units says how many, without naming them.
  The API can't tell a unit's workspace itself (that means rendering it, which runs only in a
  runner), so `iac drift` resolves the commit's units and sends those of the workspace it
  checks. What is left: a unit `iac drift` could not resolve, or a commit uploaded with
  `--no-unit-list` or by another client, is missing from the list until someone checks that
  unit; and the list is what callers with `drift` in the workspace said, so one of them can
  add a name from a repository they already hold. Resolving costs one Terragrunt render per
  unit of the commit, four at a time. This fix has not run on a real deployment.
- **`iac drift` is refused in a GitHub `pull_request` workflow.** A GitHub Actions caller may
  upload only the commit its token names, and `iac drift` uploads the default branch's latest
  commit, while a `pull_request` event's token names the pull request's merge commit, so the
  upload is refused. A commit is recorded only from a workflow run on a branch (its token's
  `ref` is `refs/heads/...`) for an event other than a pull request's; a pull request's or a
  tag's run that uploads its token's own commit (through the API) is checked without being
  recorded, and its result says so. Run drift checks from a workflow on the default branch
  (on `push` or `schedule`).
- **`iac drift --revision` needs a checkout.** It finds the units' directories in the working
  tree, so a service with no checkout checks a recorded commit through the API (`POST
  /v1/runs` with no bundle) or the remote MCP tools, not the CLI. `iac units --revision` works
  without one.
- **A recorded commit stays usable after its uploader loses access.** Once a commit is
  recorded for a workspace, anyone with `drift` there can check it, even after the uploader's
  assignment is removed. Every result still names the uploader.
- **The runner's first line takes more than a minute on GCP.** The CLI's "run accepted" line
  comes 1.7 to 4.8 seconds after the command, but the runner's own first line came 66 to 86
  seconds after the command on 2026-11-22 (52 to 62 seconds after the run was created on
  2026-11-21), almost all of it Cloud Run starting the job. A workspace's warm runner
  (`warm_runner`, a fixed monthly charge) brings it to a few seconds
  ([deploy-gcp.md](deploy-gcp.md#the-warm-runner), [validation.md](validation.md#gcp-host)).
- **On Azure, an execution the platform has not marked finished holds the next run back.**
  Container Apps starts a workspace's runner job for queued runs, but counts executions it
  still shows as running against them. Once (2026-11-22), an execution whose runner finished
  and exited 53 s after the execution started stayed "Running" for another 19 min 29 s; the
  next run of that workspace, alone in the queue, waited until then and took 19 min 53 s.
  Runs queued beyond the number of such executions start as usual. The job's replica timeout
  (the workspace's `run_timeout_minutes` plus 5 minutes) bounds the wait. See
  [validation.md](validation.md#sc-002-run-accepted-first-runner-line-and-whole-plan).
- **Azure log ingestion takes 3 to 8 minutes.** An audit line (or any other log line) can be
  queried in the Log Analytics workspaces only 3 to 8 minutes after it is written. Allow for
  that when you look for a request that just happened.
- **On GCP, Cloud Run's job run quota bounds a burst of runs.** The project may start 60 job
  runs a minute in the region by default, and the API retries a refusal for 90 seconds. On
  2026-11-22, 200 plans and 156 more runs started together had 8 runs refused with "The run
  could not be started. Try again." ([validation-gcp.md](validation-gcp.md#found-not-changed-the-job-run-quota-bounds-a-burst)).
  Nothing runs twice or is lost silently. Ask for a higher quota if you expect bursts of more
  than about 150 runs.
- **Destroying a GCP deployment has project-wide effects and needs two passes.** It turns the
  project's Data Access audit configuration off (Cloud Storage, Secret Manager, and Firestore),
  including for anything else in the project. The runner network can be deleted only about two
  hours after the last job ran, because Cloud Run holds addresses in its subnet until then; run
  `destroy` again later ([deploy-gcp.md](deploy-gcp.md#destroy)).
- **On the GCP hardened profile, a changed egress list stops sign-in for about a minute.**
  The list is in the proxy VM's boot configuration, so a change replaces the VM, and the same
  apply starts a new API revision. Until the new VM serves, a new API instance can't fetch
  `accounts.google.com`'s discovery document through it and answers every signed-in caller
  401 ("issuer unavailable" in its log, "Sign in again" to the caller, which is misleading:
  signing in again does not help). On 2026-11-24 the API accepted tokens again 58 s after
  the apply ended. Change the list when nobody is planning, and retry after a minute.

The run of 2026-11-26 on both hosts found these:

- **On GCP, a drift check shows the hashes of an object's sensitive content.** The `google`
  provider does not read a `google_storage_bucket_object`'s `content` back on refresh, so a
  change to it shows only through `md5hash` and `crc32c`, which are the MD5 and CRC32C of the
  sensitive content and are shown in clear. A short or guessable secret could be recovered
  from them. The content itself is never shown. Keep secrets out of object content, or out
  of the units your callers may drift-check.
- **Generate of a secret resource emits a block that fails its own plan.** For
  `google_secret_manager_secret_version`, the generated block sets both `secret_data` and
  `secret_data_wo` (each from a sensitive variable), which the provider refuses together, so
  the plan that follows generation fails ("one of `secret_data,secret_data_wo` must be
  specified") and `iac generate` exits 1. For `azurerm_key_vault_secret` the same happens
  with `value` and `value_wo`, and two dates are generated as empty strings. This is how
  OpenTofu's own generation behaves for these types. The configuration is in the output and
  the CLI says so; the secret's value is not. Keep one of the two attributes and fix what the
  errors name.
- **The redactor masks a secret's resource name.** In generated configuration for a
  `google_secret_manager_secret_version`, `secret = "projects/..."` (the secret's name, not
  its value) is shown as `[REDACTED]`, because the rule for secret-looking assignments
  matches it. It fails closed; fill in the name yourself.
- **A unit whose state is not onboarded gets a different refusal for a caller with one
  workspace.** As [the CLI section of the README](../README.md#the-cli) says, `iac plan` of
  such a unit falls back to the caller's only workspace, with a warning, so the platform
  denies it with `location_rule` (exit 3). A caller with several workspaces is refused
  locally with `not_onboarded` (exit 5) instead. Either way nothing is planned. A script
  that tells the two cases apart by exit code should allow for both.

## Tool and provider versions

### Tool versions are pinned in versions.env only

- **Default.** Every tool version the build, CI, and the images use is in
  [`versions.env`](../versions.env): Go, OpenTofu, Terragrunt, conftest, gitleaks, the linters,
  the code generator, Terraform for CI, the scanners, and the base images by digest. The
  Makefile, the workflows, and the image builds read it; `go.mod`'s `go` line equals
  `GO_VERSION`. A test (`tests/consistency/versions_test.go`) fails on a tool version written
  anywhere else, and on modules or roots that declare different version ranges for the same
  provider. Provider versions the runner installs are pinned in the runner image's mirror
  (`images/runner/providers.hcl`), and the sample units that pin a provider pin the mirror's
  version.
- **Why.** One place to change a version, and one version everywhere (constitution
  Principle VIII); adopters change it to match their own CI/CD (FR-009).
- **Cost or risk.** None.
- **How to change it.** Edit `versions.env` (with the matching checksum line for a tool CI
  downloads), then rebuild the images.

### Scan exceptions in a release

- **Default.** The release workflow scans both images and stops on any critical
  vulnerability. [`.trivyignore.yaml`](../.trivyignore.yaml) lists the exceptions. Each names
  one vulnerability in one file, gives the reason, and has an expiry date, after which the
  scan reports it again and the release stops. A test
  (`tests/consistency/scanexceptions_test.go`) fails on an entry without a file, a reason, or
  an expiry date, or one that is not listed here. One exception is in force:
  - `CVE-2025-68121` in `usr/local/bin/gitleaks` of the runner image, until 2027-03-01. It
    is a defect in the Go standard library's TLS session resumption, and the gitleaks release
    binary is built upstream with an affected Go toolchain. No gitleaks release built with a
    fixed toolchain exists. The runner starts gitleaks only to scan a local directory of plan
    output (`gitleaks dir`), which opens no TLS connection.
- **Why.** Without the exception no release can be published until gitleaks publishes a new
  build, and the affected code is not used.
- **Cost or risk.** The released runner image contains a binary a scanner reports as
  critically vulnerable; your own scanner will report it too. The reasoning rests on how the
  runner calls gitleaks today: a change that made gitleaks open a TLS connection would make
  the defect reachable.
- **How to change it.** Remove the entry once the image's gitleaks is built with a fixed Go
  toolchain: a newer gitleaks release (`GITLEAKS_VERSION` in `versions.env`), or gitleaks
  built from source in the image build. To refuse the exception in your own build, delete the
  entry and the release stops at the scan.

### One Terraform and OpenTofu floor

- **Default.** Every root and module declares `required_version = ">= 1.13"`, and the
  deployment guides say Terraform 1.13 or later, or OpenTofu 1.13 or later. A test
  (`tests/consistency/floor_test.go`) fails if a root, a module, a comment, or a guide states
  another floor, or if the versions CI and the runner image use are below it.
- **Why.** The floor is the lowest version at which both tools `init`, `validate` every root,
  and pass every Terraform test (`make tf-validate` and `make tf-test`). On 2026-11-22
  OpenTofu 1.9.4 and Terraform 1.9.8 ran on every root and test directory, the latest
  patch of 1.10, 1.11, and 1.12 of each ran on the directories that had failed, and
  OpenTofu 1.13.0 and Terraform 1.13.0 ran on everything and passed. The first version of
  each tool that passed:

  | Feature in use | Where | OpenTofu | Terraform |
  |---|---|---|---|
  | A `removed` block with `lifecycle { destroy = false }` | `modules/azure-platform` (Azure root) | 1.10 | 1.9 |
  | `\|\|` that stops at a true left side in a variable's validation (`var.x == null \|\| var.x.key ...`); without it a deployment with no policy archive fails | `modules/azure-workspace`, `modules/gcp-workspace` (both hosts) | 1.10 | 1.12 |
  | `plantimestamp()` unknown during `validate` (the budget's start date) | `modules/azure-platform` | 1.9 | 1.10 |
  | Function calls in a test's `run` variables | tests of `modules/gcp-hardened`, `modules/read-actions` | 1.11 | 1.9 |
  | An instance key in an `override_data` or `override_resource` target (`data.x.y[0]`) | tests of every deployment root and of `modules/azure-agent-id` and `modules/gcp-workspace`; `validate` reads the tests too | 1.13 | 1.9 |

  `required_version` applies to both tools, so one floor is the higher of the two: 1.13.
  With it, an older OpenTofu or Terraform stops at `init` with a clear message instead of
  failing later on an unsupported block or a null value.
- **Cost or risk.** Terraform 1.12 passed every check that Terraform 1.9 failed, and
  OpenTofu 1.10 to 1.12 failed only in the tests (which `validate` also reads), so they
  would most likely deploy; both are refused. Terraform 1.13.0 was released in August 2025
  and OpenTofu 1.13.0 in September 2026, so an adopter on an older OpenTofu must upgrade;
  CI and the runner image use newer versions (`versions.env`).
- **How to change it.** Raising it: change every `required_version`, the comments in the
  roots' `versions.tf`, and the guides; the consistency test lists any you miss. Lowering it
  needs the features above rewritten (for example `x == null ? true : (...)` in place of
  `||`), then the same runs at the new floor.

### Provider lock files are not committed

- **Default.** The roots and modules commit no `.terraform.lock.hcl`. Each declares a version
  range per provider, the same range in every module and root, with the highest floor any of
  them needs; `init` picks the newest version in the range.
- **Why.** The roots must work with Terraform and with OpenTofu (constitution Principle VI),
  and the two resolve providers from different registries (`registry.terraform.io` and
  `registry.opentofu.org`). A lock file records each provider under its registry's address
  with that registry's checksums, so one lock file cannot serve both tools.
- **Cost or risk.** Two `init`s at different times can pick different provider versions in
  the range, and a newer one can change a plan. `make tf-validate` and `make tf-test` run on a
  copy without lock files, with both tools, so CI sees the newest versions in each range.
- **How to change it.** In your copy, run `init` with the tool you deploy with and commit the
  root's `.terraform.lock.hcl` (remove its line from `.gitignore`); add the hashes for other
  platforms with `tofu providers lock` (or `terraform providers lock`).

### The egress proxy VMs boot from a current image

- **Default.** The hardened profiles' proxy VMs are not pinned to an image version: on Azure,
  Canonical's Ubuntu 24.04 LTS image at `latest`, resolved when the VM is created; on GCP, the
  `debian-cloud/debian-13` image family, resolved the same way. Neither VM is replaced when a
  newer image appears.
- **Why.** The VM runs an operating system, not a tool the platform builds with: it installs
  nginx from the distribution at first boot and is patched in place from then on (Azure's
  automatic guest patching, Debian's unattended upgrades). A pinned image would start out of
  date and need a manual change to receive fixes that an apply could have had.
- **Cost or risk.** Two deployments created at different times boot from different image
  builds, and a new image could change how the boot script behaves. The VM is replaced only
  when its configuration changes (for example its allowlist), and then boots from the image
  of that day.
- **How to change it.** Not a root setting. On Azure, set `source_image_reference.version` in
  `modules/azure-hardened/proxy.tf`; on GCP, `modules/gcp-hardened` accepts a Debian image
  family only (its `image` variable).

## Accepted limits

Limits of the platform as built that are accepted, each with its reason and what to do if you
can't accept it. The specification lists the same limits
([spec.md](../specs/001-speculative-plan-platform/spec.md#accepted-limits)), and so does
[security-model.md](security-model.md#accepted-limits).

| Limit | Why it is accepted | If you can't accept it |
|---|---|---|
| The hardened profiles leave two paths open: Azure's Storage and Key Vault service endpoints, and on GCP every Google API, with Secret Manager and Firestore reachable from any network | Azure: the service endpoints are what let the platform's storage and vault firewalls admit the runners' subnet. GCP: a project without an organization has no control for either | Azure: private endpoints instead, about 22 USD a month for three (not created by the root). GCP: an organization with VPC Service Controls. See [above](#accepted-limits-of-the-hardened-profiles) |
| On GCP a local agent marks itself as `local_agent` with a request header, so a developer's tool can leave the mark out | Every developer token on GCP comes from gcloud's client; a second client needs a console step, since Google's API for creating OAuth clients is gone and its replacement needs an organization. On Azure the agent's token comes from its own client. The mark is for the audit trail on both hosts, not a boundary | Run the agent as a cloud agent or service caller with its own assignment. See [the local-agent mark](#the-local-agent-mark-is-for-the-audit-trail-not-a-boundary) |
| Anyone with `drift` in a workspace, a developer included, can record a commit that others then check | The platform cannot read the repository, so it cannot verify that a commit is on the default branch; only a GitHub Actions caller's upload is bound to the commit its token names. Every result names the commit and who uploaded it | Give `drift` only to a CI identity that runs on the default branch, and `plan` to developers. See [drift checks](#drift-checks-need-the-repositorys-code) |
| On Azure, a workspace's next run can wait until Container Apps marks a finished execution done: once, 19 minutes (two of the twelve timed plans took 20 and 30 minutes; the 30-minute one was a CLI fault, since fixed) | Container Apps' job scaler counts executions it still shows as running against queued runs, and the platform cannot tell such an execution from a run in progress. The job's replica timeout, the run time limit plus 5 minutes, bounds the wait | A shorter `run_timeout_minutes`, or the warm runner, which takes runs from the queue without the scaler (run on a real Azure deployment on 2026-11-23, [validation.md](validation.md#sc-002-the-azure-warm-runner)). See [known limits](#known-limits-found-on-real-deployments) |
| Destroying a GCP deployment turns the project's Data Access audit logs off, leaves the default compute service account without Editor, and needs a second pass about two hours later for the network | The audit configuration exists only at project level, and Cloud Run holds addresses in the runner subnet after the last job | One deployment per dedicated project; `deprivilege_default_service_accounts = false` leaves Editor alone. See [project-wide changes](#gcp-project-wide-changes) |
| The steps that close GCP minimal exceptions 1 to 3 (VPC Service Controls, the organization policy `storage.restrictAuthTypes`, an internal-only OAuth consent screen) and a billing budget have never been tried | The test project has no organization and the deployer no billing-account rights | Apply and check them in your organization; each is described in [the exceptions](#accepted-exceptions-on-the-gcp-minimal-profile) |
| On GCP, a project starts at most 60 job runs a minute in a region by default, so a burst of more than about 150 runs at once has some refused with "try again" | A Google quota; every run starts a job, warm-served or not, and the API retries a refusal for 90 seconds. Nothing runs twice or is lost silently | Ask Google for a higher quota |
| An Azure subscription held one Container Apps environment in all, in every subscription tested, and the platform needs it | A limit Azure sets per subscription | A dedicated subscription for the platform ([deploy-production.md](deploy-production.md#a-dedicated-subscription-or-project)), or a quota request (not tried) |
| No CI runner with a fixed address has deployed the Azure hardened profile; every hardened apply ran from an operator's own address | On hardened, Terraform writes records through the storage account's firewall, so the machine that applies must be in `hardened.operator_cidrs`, and a fixed address for CI has a cost of its own | A self-hosted CI runner with a fixed address in `operator_cidrs`, or apply from an operator's machine ([operators reach storage from named ranges](#azure-hardened-profile-operators-reach-storage-from-named-ranges)) |

## How these decisions were made

The project's owner set the goal and the principles that are not negotiable (the
[constitution](../.specify/memory/constitution.md)) and delegated the choices between security
and cost to the people building the platform, with one instruction: do what is best for
security and cost, and record each such decision on this page. Except for the two decisions
at the end of this section, every default, exception, and limit on this page was decided
under that delegation; the owner did not approve them one by one. The owner reviews them
here, in one place. A decision the owner reverses is changed in the code, on this page, and in
the specification.

Decided under the delegation, with the date each was first recorded:

| Date | Decision | Recorded in |
|---|---|---|
| 2026-11-17 | OpenTofu with Terragrunt is the only planning engine; callers sign in with the host cloud's identity system; an idle deployment costs under 50 USD a month on both profiles, aiming for zero (SC-008) | The specification's Assumptions and SC-008 |
| 2026-11-17 | No separate resolve job: the caller names the workspace, and that workspace's runner checks the real state location (constitution 1.1.0, Principle III) | The research notes, R5 |
| 2026-11-17 | Runner egress is not restricted on the Azure minimal profile (constitution 1.1.0) | [Azure minimal profile: runner egress is not restricted](#azure-minimal-profile-runner-egress-is-not-restricted) |
| 2026-11-17 | Runner identities have no access to the shared records, and no platform identity has a key or client secret (constitution 1.2.0) | The research notes, R28 to R32 |
| 2026-11-17 | GCP developers sign in through gcloud by default; your own OAuth client is optional | [GCP: gcloud sign-in is the zero-setup default](#gcp-gcloud-sign-in-is-the-zero-setup-default) |
| 2026-11-17 | Entra Agent ID is a switch, off by default | [Azure: Entra Agent ID is off](#azure-entra-agent-id-is-off) |
| 2026-11-20 | The four exceptions of the GCP minimal profile (constitution 1.3.0) | [Accepted exceptions on the GCP minimal profile](#accepted-exceptions-on-the-gcp-minimal-profile) |
| by 2026-11-20 | The sample estate is off; one uniform request limit, counted per API instance; scheduled GitHub Actions jobs are cloud agents; drift checks run on the default branch's code | The entries of the same names above |
| 2026-11-22 | The two open paths of the hardened profiles: Azure's Storage and Key Vault service endpoints; on GCP, every Google API, and Secret Manager and Firestore without a network control | [Accepted limits of the hardened profiles](#accepted-limits-of-the-hardened-profiles) |
| 2026-11-22 | The other accepted limits | [Accepted limits](#accepted-limits) |

Every other entry on this page was decided the same way, on the date of the change that
introduced it.

Decided by the owner directly, on 2026-11-22:

- **The Azure hardened profile is validated at a proxy size that has quota.** Self-service
  vCPU quota requests for the three burstable families the proxy's cheapest sizes belong to
  (Bpsv2, Bsv2, and Basv2, in East US) were refused on the test subscription, and no support
  ticket will be filed. The hardened profile's live runs therefore use a size from a family
  with quota, which costs more, and the default size (`Standard_B2pts_v2`) is listed in the
  specification as never run on a real deployment
  ([the proxy size is checked against quota](#azure-hardened-profile-the-proxy-size-is-checked-against-quota)).
- **A runner can create output under any run of its own workspace.** This is accepted for
  this platform. An enterprise deployment should close it with per-run credentials: a
  short-lived credential scoped to one run's prefix, issued at dispatch
  ([output of a sibling run](#output-of-a-sibling-run-on-the-gcp-host)).
