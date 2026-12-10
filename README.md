# k8scmdr

k8scmdr creates disposable Kubernetes sandboxes for any Helm chart. You point
it at a chart, choose which add-ons to turn on, and get a namespace with your
build running in it and a URL to share. The namespace sits on a cluster that
k8scmdr built or adopted. Shared services such as Postgres and NATS run once
per cluster, and each sandbox gets its own tenant on them.

It is at **M1** of the v1 plan: spec types and validation (M0), and creating,
listing and destroying arm64 EKS clusters with Terraform (M1).

## Clusters

k8scmdr keeps every cluster's record (`cluster.yaml`) and Terraform state in
one S3 bucket, under `clusters/<name>/`. Listing that prefix is the
inventory, readable from any laptop. Configure the bucket once in
`~/.config/k8scmdr/config.yaml`:

```yaml
state:
  bucket: k8scmdr-state
  region: eu-west-2
awsProfile: my-sso-profile   # optional; otherwise the usual AWS_PROFILE chain

# Optional: tags for every AWS resource k8scmdr creates. ${owner} and
# ${cluster} are expanded. A Cluster's spec.aws.tags add to or override them.
tags:
  team: eng
  owner: ${owner}
requiredTags: [team, owner]   # refuse to create anything without these
```

Every cluster stays out of the way of whatever else lives in the account:

- AWS names are `k8scmdr-<name>`, and every resource (node instances and
  volumes included) carries `k8scmdr.dev/{managed,cluster,owner}` plus the
  resolved tags.
- `spec.aws.accountId` is required; k8scmdr and Terraform
  (`allowed_account_ids`) refuse to run against any other account.
- Before recording anything, `cluster up` dry-runs launching a tagged node,
  so a tagging SCP or missing permission fails in seconds, not mid-apply.
- k8scmdr always creates its own VPC; it never adopts an existing one.

```sh
k8scmdr cluster up -f examples/cluster.yaml   # ~15 min; asks before spending money
k8scmdr cluster ls
export KUBECONFIG=$(k8scmdr cluster kubeconfig dev-euw2)
k8scmdr cluster down dev-euw2
```

`cluster up` needs `terraform` (≥ 1.10) or `tofu` on PATH. The Terraform
module ships inside the binary (`internal/infra/tf/eks`): a VPC across two
AZs with one NAT gateway, and an EKS cluster with AL2023 arm64 managed node
groups. The API endpoint is public but limited to the addresses of whoever
ran `cluster up`.

## Platform (M2)

After Terraform, `cluster up` installs a fixed platform layer with the Helm
SDK (no helm binary needed). Every chart is pinned in `internal/platform`.
`cluster bootstrap NAME` re-runs only this step.

| Release | What it does |
|---|---|
| cert-manager | Issues `*.<cluster>.<zone>` from Let's Encrypt (DNS-01) once `dns.zone` exists as a public Route53 zone in the account. Until then sandboxes get HTTP only. |
| the gateway | None at first; see Gateway below. It serves the `sandboxes` Gateway in `k8scmdr-system`; sandbox HTTPRoutes attach to it as `<name>.<cluster>.<zone>`. |
| zot | The in-cluster registry on NodePort 30500. Every node's containerd serves `registry.<cluster>.<zone>/…` from it on `localhost`, so pods use the same image name you pushed. |

That is all a new cluster gets: a gateway and core servers (below) only
when its spec, or its first sandbox, asks for them.

### Gateway

A cluster runs at most one Gateway API implementation, and starts with none:

1. `cluster up`: a clean cluster.
2. Optionally pick one now: `k8scmdr cluster gateway NAME portus|envoy`, or
   `spec.gateway.implementation`. `k8scmdr cluster gateway NAME` shows it.
3. Deploy: a cluster with no gateway gets the one the Project names
   (a Project can say `gateway: envoy`), else the one picked with
   `up --gateway` or in the TUI's form, else Portus. It is installed
   before anything is built or pushed.

After that a sandbox whose Project names the other implementation is
refused; there is no second gateway, and no switching on a running cluster.

```yaml
spec:
  gateway:
    implementation: portus          # optional: install it with `cluster up`
    portus: { version: 0.5.0 }      # chart versions, whichever it gets
    envoy: { version: 1.10.0 }
    api: { version: v1.7.0, channel: experimental }
```

- **Portus:** k8scmdr server-side applies the Gateway API CRDs first
  (pinned: v1.7.0 experimental, which Portus 0.5.0 is tested against).
- **Envoy:** its chart's own CRDs, unless `api` is set.
- `core.auth` serves Dex through the gateway, so a cluster listing it needs
  `gateway.implementation`.
- Sandbox names resolve to a Service named `k8scmdr-gateway`, from the
  VPN, pods and `connect` alike: Envoy's own (EnvoyProxy fixes its name),
  or for Portus one the platform chart creates over its dataplane pods,
  since Portus names its Service after the Gateway's UID.

Nothing is exposed outside the cluster (a LoadBalancer Service would be a
public ELB). `cluster connect` reaches it from your machine through
port-forwards, until Ctrl-C:

```sh
k8scmdr cluster connect dev-euw2
#   Sandboxes  http://<name>.dev-euw2.localhost:8080  →  <name>.dev-euw2.<zone>
#   Registry   push localhost:5055/<repo>:<tag>
#              pods pull registry.dev-euw2.<zone>/<repo>:<tag>
```

Browsers and curl send `*.localhost` to 127.0.0.1, so no DNS or `/etc/hosts`
entry is needed. connect rewrites the Host header to the real name, so
HTTPRoutes only use `<name>.<cluster>.<zone>`. Forwards are reopened when a
gateway or registry pod is replaced. It is plain HTTP; port 5055 because macOS's
AirPlay receiver holds 5000.

`cluster down` first deletes every non-system namespace and waits for all
volumes to go, so EBS volumes made by the CSI driver are not left behind.
Optional config:

```yaml
acme:
  email: you@example.com   # optional
  staging: true            # untrusted certs, no rate limits
```

## VPN (WireGuard)

With `vpn: {}` in a Cluster's spec, the platform runs a WireGuard server
behind an internet-facing NLB on one UDP port (51820), plus a DNS server on
the tunnel that answers every `*.<cluster>.<zone>` name with the gateway.
WireGuard ignores packets not signed by a known peer, so the open port shows
nothing; `sourceRanges` narrows it further.

```sh
k8scmdr vpn join dev-euw2     # one command: peer, DNS, WireGuard app, connected
k8scmdr vpn check dev-euw2    # what is wrong, step by step
k8scmdr vpn ls dev-euw2
k8scmdr vpn remove dev-euw2 NAME
```

`join` adds this machine as a peer (the private key stays in
`~/.config/k8scmdr/wireguard/k8scmdr-<cluster>.conf`; the cluster keeps public
keys only), writes `/etc/resolver/<cluster>.<zone>` so only the cluster's
names go to the tunnel's DNS (sudo asks once), opens the config in the
WireGuard app (or its App Store page), starts the tunnel and waits until the
cluster answers. Running it again is safe: same key, same address, nothing
redone. Only the tunnel's DNS address and the service network go through the
tunnel; the rest of your traffic is untouched.

The registry is a route on the gateway too, so on the VPN you push
`registry.<cluster>.<zone>/<repo>:<tag>` and pods pull exactly that name.
`cluster connect` still works for anyone not on the VPN.

## Sharing a cluster

Several people, and CI, can use one cluster. Each sandbox belongs to whoever
first deployed it; only its owner or a cluster admin may deploy, extend or
delete it. Everyone else sees only their own sandboxes in `ls` and the TUI;
admins see all of them. Shared things (the core, the registry, the gateway)
stay visible to everyone.

```yaml
spec:
  owner: tmeaney          # always an admin
  admins: [alice]         # may change every sandbox
  access:
    roles:                # IAM roles besides the creator's, such as CI's
      - arn:aws:iam::123456789012:role/github-ci
```

A person is known by their AWS session name without any `@domain`: for SSO
that is the part of your email before the `@`. The cluster enforces this
itself, with a ValidatingAdmissionPolicy on every namespace that has a
`k8scmdr.dev/owner` label, so `kubectl` and `helm` by hand get the same
answer as k8scmdr. The reaper and other service accounts are not limited.
Anyone with API access can still read the core's credentials; this keeps
people out of each other's sandboxes, it is not a security boundary.

Once someone has run `vpn join`, the public API endpoint is closed, so a
newcomer reaches the API through the tunnel. An admin makes them a peer:

```sh
k8scmdr vpn invite dev-euw2 alice            # writes alice.conf: hand it over as a secret
k8scmdr vpn invite dev-euw2 ci --dns -o ci.conf
```

Alice imports `alice.conf` in the WireGuard app, then
`k8scmdr cluster kubeconfig dev-euw2` writes her kubeconfig from the state
bucket. In CI, store the config as a secret and run
`sudo wg-quick up ./ci.conf` before `k8scmdr up`. `--dns` sends all of the
runner's lookups through the tunnel, which answers the cluster's names and
forwards the rest. The CLI never prompts, so it runs unattended.

## Shared core and tenants (M3)

`spec.core` lists the shared services a cluster runs in `k8scmdr-core`; each
sandbox gets a tenant on them rather than its own copy:

```yaml
spec:
  core:
    postgres: { storage: 20Gi }   # pgvector image; tenant = database + role
    nats: { storage: 10Gi }       # JetStream; tenant = account with a quota
    auth: { provider: dex }       # tenant = OIDC client; issuer http://dex.<cluster>.<zone>
```

```sh
k8scmdr tenant create t1 -c dev-euw2 --pg-extension vector   # prints in-cluster URLs and credentials
k8scmdr tenant ls -c dev-euw2
k8scmdr tenant delete t1 -c dev-euw2                         # drops the database, streams, account and client
```

A tenant's details live in the Secret `tenant-<name>` in `k8scmdr-core`, and
running `create` again keeps its passwords. Dex's admin login is in
`core-dex-admin`. Tenants cannot connect to each other's databases.

## Projects and catalogues (M4)

A **Project** is a saved recipe for one app: its chart, the values that make
it a good sandbox, how it uses the shared core, and its add-ons. Projects live
in **catalogues**, not in k8scmdr: any directory or git repo of
`projects/<name>/project.yaml`. List yours in the config:

```yaml
catalogues:
  - ~/src/k8scmdr-catalogue                       # a local directory
  - https://github.com/org/k8scmdr-catalogue#main # or a git repo at a ref
```

`render` builds the release exactly as `up` will (with placeholder tenants),
renders it offline like `helm template`, and fails if anything cannot run in a
sandbox namespace: cluster-scoped kinds, `crds/`, objects aimed at other
namespaces, `<x>.enabled` toggles the chart does not have, drop rules that
match nothing and, with `-c`, kinds the cluster does not serve.

```sh
k8scmdr project ls
k8scmdr render --project myapp --all-addons                   # summary + check
k8scmdr render --project myapp --core nats=own -o manifest    # the YAML
k8scmdr render --project myapp --source ~/src/myapp         # your checkout, not the Project's ref
k8scmdr render -f sandbox.yaml -c dev-euw2                      # a Sandbox file, checked against a cluster
```

Values are layered in this order, later winning: the chart's
`chart.valuesFiles`, the Project's `valuesFiles`, `always`, each core
service's wiring for its mode, each add-on (with its `requires`), then the
built images. Strings in a Project are Go templates:

| Template | Gives |
|---|---|
| `{{ .Host "app" }}` | `<sandbox>-app.<cluster>.<zone>`; `{{ .Host "" }}` is `<sandbox>.<cluster>.<zone>` |
| `{{ .Tenant.<service>.<key> }}` | a tenant's connection detail, such as `.Tenant.nats.url`; `secret` names the Secret holding them all |
| `{{ .Gateway.Name }}`, `.Namespace`, `.Section` | the shared Gateway listener to attach HTTPRoutes to |
| `{{ random "name" }}` | a random value that stays the same for the sandbox's life |
| `{{ .Registry }}`, `{{ .Sandbox.Name }}`, `{{ .Cluster.Domain }}` | the obvious |

Two escape hatches, for charts that cannot be configured into shape:
`secrets` (Secrets with fixed names the chart expects, created before
install) and `drop` (rendered objects to remove). Prefer values.

## Sandboxes (M5)

```sh
k8scmdr up --project myapp --source ~/src/myapp --addon ui   # or: k8scmdr up -f sandbox.yaml
k8scmdr deploy NAME            # rebuild and redeploy as last brought up (--only IMG, --no-build)
k8scmdr ls                     # sandboxes on every cluster: pod readiness, expiry, the first problem
k8scmdr status NAME            # workloads, pods, URLs, recent warnings
k8scmdr logs NAME [POD] -f     # every pod and container, or those starting with POD
k8scmdr extend NAME --for 72h  # keep it longer than its ttl
k8scmdr down NAME              # routes, release, images, tenant, namespace (and volumes)
k8scmdr                        # the TUI: all of the above, see below
```

`-c CLUSTER` is needed only when this machine knows more than one cluster.
`up` runs, in order:

1. The namespace `sbx-<name>`, labelled with its sandbox, owner and Project.
2. One tenant on the core, on the providers of the services in `tenant`
   mode only. Each provider reads its own `core.<svc>.options` from the
   Project (postgres `extensions`; nats `maxMem`, `maxFile`; dex `public`,
   `redirectURIs`), templated like values. Unknown options are errors. Each
   service's details go into the Secret `k8scmdr-<svc>` in the namespace.
3. Images, built from the `--source` checkout for linux/arm64 and pushed to
   `registry.<cluster>.<zone>/<name>/<image>`, tagged with the commit (plus a
   timestamp when the tree is dirty). ko for `ko:` images; for Dockerfiles,
   docker if its daemon answers, else Apple's `container`. `prepare` runs
   first, in the checkout.
4. The same render and namespace check as `render`, against the cluster's
   API, before anything is applied.
5. The Project's `secrets`, then `helm upgrade --install`, waiting for its
   hooks, with `drop` applied as a post-renderer. k8scmdr then waits for the
   Deployments and StatefulSets itself, 20 minutes in all. It does not use
   `--wait`, which runs post-install hooks only once the workloads are ready:
   a chart whose pods wait on a post-install migration would never come up.

What a deploy generates (`{{ random }}` values, image tags, the spec) is kept
in the Secret `k8scmdr-sandbox` in the namespace, so running `up` or
`deploy` again keeps passwords that volumes already hold.

The platform also adds a block to the cluster's CoreDNS that answers every
`*.<cluster>.<zone>` name with the gateway, so pods reach a sandbox, Dex or
the registry by the same HTTPS name as a laptop on the VPN. Dex's issuer is
`https://dex.<cluster>.<zone>` once the cluster has its certificate.

## Reaper and ttl (M6)

Every sandbox expires. `up` and `deploy` stamp the namespace with
`k8scmdr.dev/expires-at`: the Sandbox's `ttl` (or `up --ttl`, default 24h)
from that deploy, so a sandbox in use stays. `ls` shows it and
`k8scmdr extend NAME --for 72h` moves it, as does `e` in the TUI. The
expiry is stamped again once a deploy is ready, so a slow build does not
eat into the ttl. Sandboxes deployed before M6 carry
no expiry and are never reaped.

`cluster up` (and `cluster bootstrap`) installs `k8scmdr-reaper`, one pod in
`k8scmdr-system`. Every 30 seconds it runs `down` on each sandbox whose time
has passed: its HTTPRoutes, its release (with hooks), its images in Zot
(the repositories in its record, so never another sandbox's), its tenant on
the core, then its namespace and volumes. Each reaper install deletes the
previous reaper image. Nothing per sandbox is in DNS: the
cluster's wildcard record covers them all.

The reaper is a small linux/arm64 binary (`cmd/k8scmdr-reaper`) carried
inside k8scmdr. `cluster up` pushes it as a one-layer image to the cluster's
own Zot through a port-forward, tagged with its digest, so it needs no
public registry, works before the VPN exists, and always matches the
k8scmdr that installed it. It reads the Cluster record from a ConfigMap and
reaches the core's Services directly. Its ClusterRole may read and delete
anything, and write only namespaces, Secrets and pods.

`make build` builds the reaper first. A plain `go build` leaves it out, and
`cluster up` then says so.

## The TUI

`k8scmdr` with no arguments opens the TUI, which does everything above
without remembering a command:

| Key | |
|---|---|
| `n` | New sandbox: pick a Project from your catalogues, then its name, checkout, add-ons, core modes, cluster and lifetime. Progress shows as a checklist of steps, then its URL and login. |
| `enter` | Open the sandbox: URLs, login, expiry, workloads, pods, warnings. `tab` switches to its logs. |
| `l` | Its logs, every pod in its own colour. `p` cycles through pods, `f` follows. |
| `d` | Rebuild and redeploy it. |
| `e` | Keep it longer: 2 hours to a week. |
| `x` | Delete it, after you confirm. |
| `o` / `c` | Open its URL; copy its password. |
| `t` | A deploy keeps running if you leave its screen; `t` brings it back. |

The list covers every cluster this machine has a kubeconfig for, with each
sandbox's state, pods, age and expiry, and a preview of the selected one.
The form suggests the checkout you last built a Project from. Everything
runs through the same code as the CLI.

## Use it today

```sh
make build
./bin/k8scmdr validate -f examples/sandbox.yaml   # check a file
./bin/k8scmdr                                     # open the TUI
```

`validate` applies defaults and checks each document against the same schema
and CEL rules the future k8scmdr API server will enforce. Unknown fields are
errors, not silently dropped.

### Editor autocomplete

`schemas/*.schema.json` are generated from the CRDs. VS Code with the YAML
extension maps them automatically through `.vscode/settings.json` for files
named `sandbox*.yaml`, `cluster*.yaml` and `project*.yaml`. Elsewhere, add a
modeline on the first line:

```yaml
# yaml-language-server: $schema=<path>/schemas/sandbox.schema.json
```

## The three kinds

| Kind | What it is |
|---|---|
| `Sandbox` | One disposable environment: a chart (or a saved Project), a target cluster, core modes, add-ons, images to build, a TTL. |
| `Project` | A saved, shareable recipe for one app: chart, images, add-on catalogue, core wiring. Optional. |
| `Cluster` | Somewhere sandboxes run: EKS or k3s that k8scmdr creates with Terraform, or an existing cluster it adopts. arm64 only. |

The API group `k8scmdr.dev` is a placeholder until the real domain is chosen.

## Layout

| Path | What |
|---|---|
| `api/v1alpha1/` | The spec types. Validation lives here as kubebuilder markers and CEL rules. |
| `config/crd/` | Generated CRDs, embedded into the binary. Do not edit. |
| `schemas/` | Generated JSON Schemas for editors. Do not edit. |
| `internal/spec/` | Parsing, defaulting and validation against the embedded CRDs. |
| `internal/project/` | Catalogues, chart fetching, values layering, offline render and the namespace check. |
| `internal/vpn/` | The WireGuard server's key, peers and configs. |
| `internal/sandbox/` | A sandbox's lifecycle: tenants, images, install, record, status, logs, teardown. |
| `internal/build/` | Image builds for linux/arm64: ko, docker or Apple container. |
| `internal/reaper/` | Finds and tears down expired sandboxes; `image/` carries the binary and its chart. |
| `cmd/k8scmdr-reaper/` | The reaper's in-cluster binary. |
| `internal/tui/` | The TUI (Bubble Tea v2, Bubbles, huh). It has its own types; `cmd/k8scmdr/tui.go` connects them to the rest. |
| `cmd/k8scmdr/` | The CLI. |
| `docs/research/` | Prior-art research behind the design. |

## Changing the spec

1. Edit the types in `api/v1alpha1/`.
2. Run `make generate` to regenerate the deepcopy code, CRDs and JSON Schemas.
3. Add a case to `internal/spec/spec_test.go` for any new rule.
4. Run `make check`. It fails if generated files are stale.
