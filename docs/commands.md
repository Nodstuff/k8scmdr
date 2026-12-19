# Command reference

<!-- Generated from the CLI's help by `make docs`. Do not edit. -->

Every command, as `k8scmdr <command> --help` prints it. For how the
pieces fit together, start with the [README](../README.md).

- [`k8scmdr`](#k8scmdr) — Disposable Kubernetes sandboxes for any Helm chart
- [`k8scmdr cluster`](#k8scmdr-cluster) — Create, list and destroy clusters that host sandboxes
  - [`k8scmdr cluster bootstrap`](#k8scmdr-cluster-bootstrap) — Install or upgrade the platform layer on an existing cluster, without Terraform
  - [`k8scmdr cluster connect`](#k8scmdr-cluster-connect) — Reach a cluster's sandboxes and registry from this machine
  - [`k8scmdr cluster down`](#k8scmdr-cluster-down) — Destroy a cluster and everything Terraform made for it
  - [`k8scmdr cluster env`](#k8scmdr-cluster-env) — Print the shell exports that point kubectl and the AWS CLI at a cluster
  - [`k8scmdr cluster gateway`](#k8scmdr-cluster-gateway) — Show the cluster's gateway, or install one on a cluster that has none
  - [`k8scmdr cluster kubeconfig`](#k8scmdr-cluster-kubeconfig) — Print the path of a cluster's kubeconfig, writing it first on a machine that has none
  - [`k8scmdr cluster ls`](#k8scmdr-cluster-ls) — List every cluster in the state bucket
  - [`k8scmdr cluster up`](#k8scmdr-cluster-up) — Create a cluster, or apply changes to an existing one
- [`k8scmdr deploy`](#k8scmdr-deploy) — Rebuild a sandbox's images and deploy it again, as it was last brought up
- [`k8scmdr down`](#k8scmdr-down) — Delete a sandbox: its release, owned namespaces, namespace, volumes and tenant
- [`k8scmdr extend`](#k8scmdr-extend) — Keep a sandbox for longer
- [`k8scmdr logs`](#k8scmdr-logs) — Stream a sandbox's logs, every pod and container, or those whose name starts with POD-PREFIX
- [`k8scmdr ls`](#k8scmdr-ls) — List the sandboxes on every cluster
- [`k8scmdr project`](#k8scmdr-project) — List the Projects in your catalogues
  - [`k8scmdr project ls`](#k8scmdr-project-ls) — List Projects, their add-ons and core services
- [`k8scmdr render`](#k8scmdr-render) — Render a sandbox's chart offline and check it can run in a namespace
- [`k8scmdr status`](#k8scmdr-status) — Show a sandbox's workloads, pods, URLs and recent warnings
- [`k8scmdr tenant`](#k8scmdr-tenant) — Create and delete tenants on a cluster's shared core services
  - [`k8scmdr tenant create`](#k8scmdr-tenant-create) — Create a tenant, or bring an existing one up to date, and print its connection details
  - [`k8scmdr tenant delete`](#k8scmdr-tenant-delete) — Delete a tenant and all its data from every core service
  - [`k8scmdr tenant get`](#k8scmdr-tenant-get) — Print a tenant's connection details
  - [`k8scmdr tenant ls`](#k8scmdr-tenant-ls) — List a cluster's tenants
- [`k8scmdr up`](#k8scmdr-up) — Create or update a sandbox and print its URLs
- [`k8scmdr validate`](#k8scmdr-validate) — Check Sandbox, Project and Cluster files against the spec
- [`k8scmdr version`](#k8scmdr-version) — Print the version
- [`k8scmdr vpn`](#k8scmdr-vpn) — Join a cluster's WireGuard VPN to reach sandboxes by their real names
  - [`k8scmdr vpn check`](#k8scmdr-vpn-check) — Check this machine reaches the cluster over the VPN, step by step
  - [`k8scmdr vpn invite`](#k8scmdr-vpn-invite) — Make a VPN peer for someone else, or for CI, and write its config
  - [`k8scmdr vpn join`](#k8scmdr-vpn-join) — Connect this machine to a cluster's VPN
  - [`k8scmdr vpn ls`](#k8scmdr-vpn-ls) — List the cluster's VPN peers and its endpoint
  - [`k8scmdr vpn remove`](#k8scmdr-vpn-remove) — Remove a peer; its config stops working at once

## k8scmdr

Disposable Kubernetes sandboxes for any Helm chart.

With no command, k8scmdr opens a terminal UI listing every sandbox on every
cluster, where n makes a new one. The commands below do the same from a
shell or CI. Start with `k8scmdr cluster up` for a cluster of your own, or
`k8scmdr vpn join NAME --config FILE` for one someone else runs.

```text
k8scmdr
```

Commands:

- [`k8scmdr cluster`](#k8scmdr-cluster) — Create, list and destroy clusters that host sandboxes
- [`k8scmdr deploy`](#k8scmdr-deploy) — Rebuild a sandbox's images and deploy it again, as it was last brought up
- [`k8scmdr down`](#k8scmdr-down) — Delete a sandbox: its release, owned namespaces, namespace, volumes and tenant
- [`k8scmdr extend`](#k8scmdr-extend) — Keep a sandbox for longer
- [`k8scmdr logs`](#k8scmdr-logs) — Stream a sandbox's logs, every pod and container, or those whose name starts with POD-PREFIX
- [`k8scmdr ls`](#k8scmdr-ls) — List the sandboxes on every cluster
- [`k8scmdr project`](#k8scmdr-project) — List the Projects in your catalogues
- [`k8scmdr render`](#k8scmdr-render) — Render a sandbox's chart offline and check it can run in a namespace
- [`k8scmdr status`](#k8scmdr-status) — Show a sandbox's workloads, pods, URLs and recent warnings
- [`k8scmdr tenant`](#k8scmdr-tenant) — Create and delete tenants on a cluster's shared core services
- [`k8scmdr up`](#k8scmdr-up) — Create or update a sandbox and print its URLs
- [`k8scmdr validate`](#k8scmdr-validate) — Check Sandbox, Project and Cluster files against the spec
- [`k8scmdr version`](#k8scmdr-version) — Print the version
- [`k8scmdr vpn`](#k8scmdr-vpn) — Join a cluster's WireGuard VPN to reach sandboxes by their real names

## k8scmdr cluster

A cluster is an EKS cluster that k8scmdr creates and destroys with Terraform,
plus the platform it installs on it: certificates, a registry, the reaper,
and optionally a VPN, shared services and operators. Every cluster's record
lives in the state bucket, so any machine with access sees the same list.

Commands:

- [`k8scmdr cluster bootstrap`](#k8scmdr-cluster-bootstrap) — Install or upgrade the platform layer on an existing cluster, without Terraform
- [`k8scmdr cluster connect`](#k8scmdr-cluster-connect) — Reach a cluster's sandboxes and registry from this machine
- [`k8scmdr cluster down`](#k8scmdr-cluster-down) — Destroy a cluster and everything Terraform made for it
- [`k8scmdr cluster env`](#k8scmdr-cluster-env) — Print the shell exports that point kubectl and the AWS CLI at a cluster
- [`k8scmdr cluster gateway`](#k8scmdr-cluster-gateway) — Show the cluster's gateway, or install one on a cluster that has none
- [`k8scmdr cluster kubeconfig`](#k8scmdr-cluster-kubeconfig) — Print the path of a cluster's kubeconfig, writing it first on a machine that has none
- [`k8scmdr cluster ls`](#k8scmdr-cluster-ls) — List every cluster in the state bucket
- [`k8scmdr cluster up`](#k8scmdr-cluster-up) — Create a cluster, or apply changes to an existing one

## k8scmdr cluster bootstrap

Runs only the last step of `cluster up`: installs or upgrades the platform
(cert-manager, the registry, the reaper, the VPN, the core and operators)
from the cluster's recorded spec. Terraform is not run, so AWS resources
are left as they are. Use it after upgrading k8scmdr, or to repair the
platform.

```text
k8scmdr cluster bootstrap NAME
```

Examples:

```sh
k8scmdr cluster bootstrap dev
```

## k8scmdr cluster connect

Serves every sandbox at http://&lt;name&gt;.&lt;cluster&gt;.localhost:PORT and the
cluster's registry at localhost:PORT, through port-forwards. Nothing is
exposed outside the cluster. Runs until Ctrl-C.

```text
k8scmdr cluster connect NAME [flags]
```

Examples:

```sh
k8scmdr cluster connect dev
curl http://alice-myapp.dev.localhost:8080
```

| Flag | Default | |
|---|---|---|
| `--http-port` | `8080` | local port for sandboxes; a free one when the default is taken |
| `--registry-port` | `5055` | local port for the registry (5000 is taken by AirPlay on macOS) |
| `-v`, `--verbose` |  | log port-forward activity |

## k8scmdr cluster down

Deletes what runs in the cluster in an order that leaves no volumes or load
balancers behind, runs `terraform destroy`, then removes the cluster's
records from the state bucket. It asks first.

It refuses while sandboxes remain, and when it cannot reach the cluster to
count them and empty it, such as when the API's public endpoint is closed
and this machine's VPN tunnel is down. --force overrides both; public DNS
records k8scmdr made are removed even then.

Ctrl-C stops Terraform gracefully; see docs/clusters.md for recovering
from an interrupted run.

```text
k8scmdr cluster down NAME [flags]
```

Examples:

```sh
k8scmdr cluster down dev
k8scmdr cluster down dev --force -y   # sandboxes and all, no prompt
```

| Flag | Default | |
|---|---|---|
| `--force` |  | destroy even if sandboxes remain |
| `-y`, `--yes` |  | skip the confirmation prompt |

## k8scmdr cluster env

Prints KUBECONFIG (through the VPN tunnel when it is up), AWS_PROFILE and
AWS_REGION for the cluster, with its EKS name and hostnames as comments.
Use it to run kubectl, helm or the AWS CLI against the cluster by hand.

```text
k8scmdr cluster env NAME
```

Examples:

```sh
eval "$(k8scmdr cluster env dev)"
kubectl get pods -A
```

## k8scmdr cluster gateway

A cluster starts with no gateway; the first sandbox deployed installs the
one its Project names, else Portus. This installs one before that, or shows
which one the cluster runs. A cluster runs one: it refuses the other.

```text
k8scmdr cluster gateway NAME [portus|envoy]
```

Examples:

```sh
k8scmdr cluster gateway dev          # which one it runs
k8scmdr cluster gateway dev envoy    # install Envoy Gateway now
```

## k8scmdr cluster kubeconfig

Print the path of a cluster's kubeconfig, writing it first on a machine
that has none. The kubeconfig holds no credential: it gets a token from
`aws eks get-token` with your AWS profile each time. When this machine's
VPN tunnel is up, the path printed is the one that goes through it, so run
it again after joining or leaving the VPN.

With --as, write and print a kubeconfig that acts as one of the cluster's
spec.access.namespaced identities instead: it may change only that
identity's namespaces, so the platform's releases and other tenants are out
of its reach.

```text
k8scmdr cluster kubeconfig NAME [flags]
```

Examples:

```sh
export KUBECONFIG=$(k8scmdr cluster kubeconfig dev)
export KUBECONFIG=$(k8scmdr cluster kubeconfig dev --as hub)
```

| Flag | Default | |
|---|---|---|
| `--as` |  | act as this spec.access.namespaced identity |

## k8scmdr cluster ls

Lists every cluster recorded in the state bucket, from any machine: its
provider, region, phase (Ready once `cluster up` has finished), owner and age.

```text
k8scmdr cluster ls
```

Examples:

```sh
k8scmdr cluster ls
```

## k8scmdr cluster up

Records the cluster in the state bucket, runs Terraform (a VPC and an EKS
cluster), then installs the platform. It shows what it will do and asks
first. Creating a cluster takes about 15 minutes and costs money until
`cluster down`.

Run it again after editing the file to apply the change; it is also how you
upgrade Kubernetes (one minor version at a time) and the platform.

```text
k8scmdr cluster up -f cluster.yaml [flags]
```

Examples:

```sh
k8scmdr cluster up -f dev.yaml
k8scmdr cluster up -f dev.yaml -y   # no prompt, for scripts
```

| Flag | Default | |
|---|---|---|
| `-f`, `--file` |  | Cluster file |
| `-y`, `--yes` |  | skip the confirmation prompt |

## k8scmdr deploy

Deploys an existing sandbox again with the settings it was last brought up
with: the same Project, checkout, add-ons and shared-service modes. Images
are rebuilt from the checkout and pushed; passwords and the tenant are kept.
Use it after changing your code. The sandbox's lifetime starts again.

```text
k8scmdr deploy NAME [flags]
```

Examples:

```sh
k8scmdr deploy alice-myapp
k8scmdr deploy alice-myapp --only api   # rebuild one image, reuse the rest
k8scmdr deploy alice-myapp --no-build   # just reinstall the chart
```

| Flag | Default | |
|---|---|---|
| `--builder` |  | Dockerfile builder: docker or container |
| `--catalogue` |  | catalogue directory or git URL (repeatable) |
| `-c`, `--cluster` |  | cluster (default: your only cluster) |
| `--no-build` |  | reuse the images the last deploy pushed |
| `--only` |  | rebuild only these images and reuse the rest |

## k8scmdr down

Deletes a sandbox now, rather than waiting for its lifetime to run out: its
routes, its Helm release (with hooks), its images in the registry, the
namespaces it owns, its tenant on the shared services, then its namespace
and volumes. Only the sandbox's owner or a cluster admin may delete it.

```text
k8scmdr down NAME [flags]
```

Examples:

```sh
k8scmdr down alice-myapp
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster (default: your only cluster) |

## k8scmdr extend

Sets the sandbox to be deleted --for from now, instead of when its ttl runs out.

```text
k8scmdr extend NAME [flags]
```

Examples:

```sh
k8scmdr extend alice-myapp
k8scmdr extend alice-myapp --for 72h
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster (default: your only cluster) |
| `--for` | `24h0m0s` | how long from now |

## k8scmdr logs

Prints the logs of every container in the sandbox, each line prefixed with
its pod and container, or only the pods whose name starts with POD-PREFIX.
With -f it keeps streaming the pods that were running when it started.

```text
k8scmdr logs NAME [POD-PREFIX] [flags]
```

Examples:

```sh
k8scmdr logs alice-myapp
k8scmdr logs alice-myapp api -f   # only pods named api*, and follow
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster (default: your only cluster) |
| `-f`, `--follow` |  | keep streaming |
| `--tail` | `50` | lines per container to start from (-1 for all) |

## k8scmdr ls

Lists the sandboxes on every cluster in the state bucket that this machine
has a kubeconfig for, or on one with -c, and notes on stderr the clusters
it leaves out or that are not Ready. EXPIRES is when the cluster's reaper
deletes the sandbox; deploying again or `k8scmdr extend` moves it. A
sandbox well overdue gets a warning: the reaper is down or failing.
PROBLEM is the first thing stopping it from being ready. You see your own
sandboxes; cluster admins see everyone's.

```text
k8scmdr ls [flags]
```

Examples:

```sh
k8scmdr ls
k8scmdr ls -c dev
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | only this cluster |

## k8scmdr project

A Project is a saved recipe for one app: its chart, values, images and
add-ons. Projects live in catalogues, the directories and git repos listed
under `catalogues:` in ~/.config/k8scmdr/config.yaml.

Commands:

- [`k8scmdr project ls`](#k8scmdr-project-ls) — List Projects, their add-ons and core services

## k8scmdr project ls

Lists every Project in your catalogues (or in those given with --catalogue):
the shared services it can use, its add-ons and which catalogue it is in.
Git catalogues are fetched first.

```text
k8scmdr project ls [flags]
```

Examples:

```sh
k8scmdr project ls
k8scmdr project ls --catalogue https://github.com/org/k8scmdr-catalogue#main
```

| Flag | Default | |
|---|---|---|
| `--catalogue` |  | catalogue directory or git URL (repeatable) |

## k8scmdr render

Fetches the chart, layers the values exactly as `up` will (with placeholder
tenants), renders it like `helm template` and lists anything that cannot run
in a sandbox namespace: cluster-scoped kinds, CRDs, objects aimed at other
namespaces and, with --cluster, kinds the cluster does not serve. Exits 1 when
there are problems. Use it to check a Project before deploying it.

```text
k8scmdr render (-f SANDBOX | --project NAME) [flags]
```

Examples:

```sh
k8scmdr render --project myapp --all-addons          # summary and check
k8scmdr render --project myapp -o manifest           # the YAML
k8scmdr render --project myapp --source ~/src/myapp  # your checkout's chart
k8scmdr render -f sandbox.yaml -c dev                # check kinds against a cluster
```

| Flag | Default | |
|---|---|---|
| `--addon` |  | add-on to turn on, with --project (repeatable) |
| `--all-addons` |  | turn on every add-on, with --project |
| `--catalogue` |  | catalogue directory or git URL (repeatable; replaces the config's catalogues) |
| `-c`, `--cluster` |  | take the domain from this cluster and check kinds against it |
| `--core` |  | core mode, such as postgres=own, with --project (repeatable) |
| `-f`, `--file` |  | Sandbox file |
| `--name` | `render` | sandbox name, with --project |
| `-o`, `--output` | `summary` | summary, manifest or values |
| `--project` |  | render a Project from a catalogue instead of a Sandbox file |
| `--source` |  | use this local checkout instead of the Project's chart source, with --project |
| `-v`, `--verbose` |  | show fetch progress |

## k8scmdr status

Shows one sandbox in detail: its URLs, when it expires, its workloads,
every pod and its state, recent warning events, and what it owns outside
its namespace (other namespaces and cluster-scoped objects). Start here
when a sandbox is not ready.

```text
k8scmdr status NAME [flags]
```

Examples:

```sh
k8scmdr status alice-myapp
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster (default: your only cluster) |

## k8scmdr tenant

A tenant is one sandbox's share of the core: a Postgres database, a NATS
account and a Dex client, on whichever of those the cluster runs
(spec.core). Sandboxes get one automatically; these commands are for
trying the core by hand.

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster the tenant lives on |

Commands:

- [`k8scmdr tenant create`](#k8scmdr-tenant-create) — Create a tenant, or bring an existing one up to date, and print its connection details
- [`k8scmdr tenant delete`](#k8scmdr-tenant-delete) — Delete a tenant and all its data from every core service
- [`k8scmdr tenant get`](#k8scmdr-tenant-get) — Print a tenant's connection details
- [`k8scmdr tenant ls`](#k8scmdr-tenant-ls) — List a cluster's tenants

## k8scmdr tenant create

Creates a tenant on every shared service the cluster runs: a database and
role on Postgres, an account on NATS and an OIDC client on Dex. Prints the
in-cluster addresses and credentials, which are also kept in the Secret
tenant-NAME in k8scmdr-core. Running it again keeps the passwords.

```text
k8scmdr tenant create NAME [flags]
```

Examples:

```sh
k8scmdr tenant create t1 -c dev --pg-extension vector
```

| Flag | Default | |
|---|---|---|
| `--pg-extension` |  | Postgres extension to create in the tenant's database, such as vector |
| `--redirect-uri` |  | OIDC redirect URI for the tenant's Dex client (default http://NAME.&lt;cluster&gt;.&lt;zone&gt;/callback) |
| `-c`, `--cluster` |  | cluster the tenant lives on |

## k8scmdr tenant delete

Drops the tenant's database and role, its NATS account and streams, and its
Dex client, then its Secret. The data cannot be recovered.

```text
k8scmdr tenant delete NAME
```

Examples:

```sh
k8scmdr tenant delete t1 -c dev
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster the tenant lives on |

## k8scmdr tenant get

Prints a tenant's in-cluster addresses and credentials for each shared service.

```text
k8scmdr tenant get NAME
```

Examples:

```sh
k8scmdr tenant get t1 -c dev
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster the tenant lives on |

## k8scmdr tenant ls

Lists the tenants on a cluster's shared services, sandboxes' included.

```text
k8scmdr tenant ls
```

Examples:

```sh
k8scmdr tenant ls -c dev
```

| Flag | Default | |
|---|---|---|
| `-c`, `--cluster` |  | cluster the tenant lives on |

## k8scmdr up

Creates the sandbox's namespace and its tenant on the cluster's core, builds
its images from your checkout and pushes them to the cluster's registry, then
installs the chart and waits until it is ready. With --project and no
--source, nothing is built and the chart's own images run. Running it again
deploys again with the same passwords and tenant.

```text
k8scmdr up (-f SANDBOX | --project NAME) [-c CLUSTER] [flags]
```

Examples:

```sh
k8scmdr up --project myapp --source ~/src/myapp --addon ui
k8scmdr up -f sandbox.yaml
```

| Flag | Default | |
|---|---|---|
| `--addon` |  | add-on to turn on, with --project (repeatable) |
| `--all-addons` |  | turn on every add-on, with --project |
| `--builder` |  | Dockerfile builder: docker or container (default: whichever is running) |
| `--catalogue` |  | catalogue directory or git URL (repeatable; replaces the config's) |
| `-c`, `--cluster` |  | cluster (default: the Sandbox's target, or your only cluster) |
| `--core` |  | core mode such as postgres=own, with --project (repeatable) |
| `-f`, `--file` |  | Sandbox file |
| `--gateway` |  | on a cluster with no gateway yet: install portus or envoy (default: the Project's, else portus) |
| `--name` |  | sandbox name, with --project (default &lt;user&gt;-&lt;project&gt;) |
| `--no-build` |  | reuse the images the last deploy pushed |
| `--project` |  | Project from a catalogue |
| `--source` |  | local checkout to build images and take the chart from, with --project |
| `--ttl` |  | delete the sandbox this long after this deploy (default: the Sandbox's ttl, or 24h) |
| `-v`, `--verbose` |  | show fetch progress |

## k8scmdr validate

Applies defaults and checks each document against the same schema and CEL
rules k8scmdr enforces, and reports every problem with its field. It needs no
cluster or network. Use -f - to read stdin.

```text
k8scmdr validate -f FILE [-f FILE...] [flags]
```

Examples:

```sh
k8scmdr validate -f dev.yaml -f projects/myapp/project.yaml
```

| Flag | Default | |
|---|---|---|
| `-f`, `--file` |  | file to check (repeatable, - for stdin) |

## k8scmdr version

Prints the version of this k8scmdr binary, such as 0.1.7.

```text
k8scmdr version
```

Examples:

```sh
k8scmdr version
```

## k8scmdr vpn

A cluster with `vpn: {}` in its spec runs a WireGuard server. On the VPN,
this machine reaches sandboxes, the registry and the Kubernetes API by their
real names (https://&lt;name&gt;.&lt;cluster&gt;.&lt;zone&gt;), and the API's public endpoint
can stay closed. Only the cluster's traffic goes through the tunnel.

Commands:

- [`k8scmdr vpn check`](#k8scmdr-vpn-check) — Check this machine reaches the cluster over the VPN, step by step
- [`k8scmdr vpn invite`](#k8scmdr-vpn-invite) — Make a VPN peer for someone else, or for CI, and write its config
- [`k8scmdr vpn join`](#k8scmdr-vpn-join) — Connect this machine to a cluster's VPN
- [`k8scmdr vpn ls`](#k8scmdr-vpn-ls) — List the cluster's VPN peers and its endpoint
- [`k8scmdr vpn remove`](#k8scmdr-vpn-remove) — Remove a peer; its config stops working at once

## k8scmdr vpn check

Checks, in order, that the API answers through the tunnel, that this
machine's tunnel key is a peer's, that the VPN's load balancer has an address, that
/etc/resolver sends the cluster's names to the tunnel, and that the
registry answers by its real name. Each failure says how to fix it.

```text
k8scmdr vpn check CLUSTER
```

Examples:

```sh
k8scmdr vpn check dev
```

## k8scmdr vpn invite

Adds peer PEER to the cluster's WireGuard server with a new key and writes
its config, for a colleague whose machine cannot reach the API yet (the
public endpoint closes once someone joins) or for a CI job. Hand the file
over as a secret: it holds the peer's private key. `vpn remove` revokes it.
If PEER exists, invite refuses unless --replace, which gives it the new key
and stops its old config.

The colleague, or the CI job, installs it with
`k8scmdr vpn join CLUSTER --config PEER.conf`, then runs
`k8scmdr cluster kubeconfig CLUSTER`. --dns is for a Linux machine or CI
runner: it sends all of its DNS through the tunnel, which answers the
cluster's names and forwards the rest.

--limited is for someone who only uses what the cluster serves: the server
lets the peer reach the tunnel's DNS and the gateway's HTTPS, and nothing
else, whatever its config says. The gateway serves the registry too, so set
spec.registry.pushAuth as well, or the peer can still replace images. A
limited peer cannot reach the API, so it imports PEER.conf into WireGuard
itself instead of running `vpn join`.

```text
k8scmdr vpn invite CLUSTER PEER [flags]
```

Examples:

```sh
k8scmdr vpn invite dev alice                 # writes alice.conf
k8scmdr vpn invite dev ci --dns -o ci.conf   # for a CI runner
k8scmdr vpn invite dev bob --limited         # only what the gateway serves
```

| Flag | Default | |
|---|---|---|
| `--dns` |  | send all DNS through the tunnel (for Linux and CI; macOS uses /etc/resolver from vpn join) |
| `--limited` |  | let the peer reach only the tunnel's DNS and the gateway's HTTPS |
| `-o`, `--output` |  | where to write the config (default PEER.conf) |
| `--replace` |  | give an existing peer of the same name a new key; the config holding its old key stops working |

## k8scmdr vpn join

Adds this machine to the cluster's WireGuard server, sends the cluster's names
to the tunnel's DNS (asking for your password once), opens the tunnel in the
WireGuard app and waits until sandboxes answer. Running it again is safe: it
keeps your key and address and skips what is already done. A new key for a
peer name that exists needs --replace, as the config holding the old key
stops working.

Once the tunnel works it closes the API's public endpoint, so from then on
everyone reaches the cluster through the VPN (--keep-public-api leaves it
open). It needs the API, so the first machine joins while the endpoint is
still open.

After that, a machine joins with a config an admin made for it with
`vpn invite`: --config installs it the same way, without needing the API
first, so k8scmdr finds the tunnel.

```text
k8scmdr vpn join CLUSTER [flags]
```

Examples:

```sh
k8scmdr vpn join dev
k8scmdr vpn join dev --config alice.conf   # with a config from `vpn invite`
```

| Flag | Default | |
|---|---|---|
| `--config` |  | a config file from vpn invite, to install instead of adding a peer |
| `--keep-public-api` |  | leave the cluster's public API endpoint open (others still have to join) |
| `--name` |  | peer name (default &lt;user&gt;-&lt;host&gt;) |
| `--no-dns` |  | do not write /etc/resolver/&lt;domain&gt; |
| `--no-open` |  | do not open the config in the WireGuard app |
| `-o`, `--output` |  | where to write the config (default ~/.config/k8scmdr/wireguard/k8scmdr-CLUSTER.conf) |
| `--reimport` |  | open the config in the app even if it has not changed |
| `--replace` |  | give an existing peer of the same name this machine's key; the config holding its old key stops working |
| `--wait` | `3m0s` | how long to wait for the tunnel to work (0 to skip) |

## k8scmdr vpn ls

Prints the VPN's public endpoint (its load balancer's address and port),
then every peer: its name, tunnel address, whether it has full or limited
access (see `vpn invite --limited`), who added it and when.

```text
k8scmdr vpn ls CLUSTER
```

Examples:

```sh
k8scmdr vpn ls dev
```

## k8scmdr vpn remove

Removes PEER from the cluster's WireGuard server. Its config stops working
at once; the machine needs `vpn join` or a new `vpn invite` to come back.

```text
k8scmdr vpn remove CLUSTER PEER
```

Examples:

```sh
k8scmdr vpn remove dev alice
```
