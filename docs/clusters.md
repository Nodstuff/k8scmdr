# Clusters

## State

k8scmdr keeps every cluster's record and its Terraform state in one S3
bucket, under `clusters/<name>/`. Listing that prefix is the inventory, so
`k8scmdr cluster ls` shows the same clusters from any machine. Configure the
bucket once in `~/.config/k8scmdr/config.yaml`, or with
`K8SCMDR_STATE_BUCKET` and `K8SCMDR_STATE_REGION` (and optionally
`K8SCMDR_AWS_PROFILE`):

```yaml
state:
  bucket: my-k8scmdr-state
  region: eu-west-2
awsProfile: my-sso-profile   # optional; otherwise the usual AWS credential chain

# Optional: tags for every AWS resource k8scmdr creates. ${owner} and
# ${cluster} are expanded. A Cluster's spec.aws.tags add to or override them.
tags:
  team: eng
  owner: ${owner}
requiredTags: [team, owner]   # refuse to create anything without these

acme:
  email: you@example.com      # optional, for Let's Encrypt
  staging: true               # optional: untrusted certificates, no rate limits
```

### The record

Each record is written only if nobody else has written it since this run
read it (S3 conditional writes), so two runs on one cluster cannot overwrite
each other: the second stops and says another run may be working on it.
`cluster down` deletes the record the same way; where the bucket refuses a
conditional delete, it checks the record's version just before deleting it
instead.

The record holds the spec Terraform last applied. A `cluster up` that fails
leaves it as it was, marked `Degraded` with the cause, so `cluster
bootstrap`, `cluster down` and the checks before removing an operator or a
core service act on what the cluster is, not on what the failed run asked
for. Every failure after Terraform has run, the platform install included,
leaves `Degraded` with its cause.

Each write by a release records its version. A k8scmdr older than that
refuses to change the cluster (`cluster up`, `bootstrap`, `down`, closing
the endpoint, installing the first gateway, including through the first
sandbox deploy) and says which version to upgrade to, rather than drop what
the newer one added and put its own older module and charts back. A
development build (a Go pseudo-version such as
`v0.1.10-0.20261219120000-abcdef123456`, or one ending `+dirty`) leaves the
recorded version as it was: it may change a cluster a release no newer than
its base last changed, and that release may change it again afterwards,
dropping anything only the development build knows. A development build
older than the recorded release is refused like any other. A build with no
version (not a release, and not built with `make build` in a git checkout)
refuses to change a cluster that has a recorded version. Commands that only read the record, and sandbox deploys on a
cluster that already runs a gateway, work with any version. A field the
record holds that this k8scmdr does not know is skipped when reading, and
dropped by the next write, which the version check allows only for a field
this version has removed. `cluster ls` lists records it cannot parse at all
as warnings.

## Creating and destroying

```sh
k8scmdr cluster up -f cluster.yaml     # about 15 minutes; asks first (-y skips)
k8scmdr cluster ls                     # every cluster in the state bucket, from any machine
k8scmdr cluster kubeconfig dev         # prints the kubeconfig's path, writing it if this machine has none
k8scmdr cluster down dev               # asks first (-y skips)
```

`cluster up` also applies changes: edit the file and run it again. The
Terraform module ships inside the binary (`internal/infra/tf/eks`): a VPC
across two availability zones with one NAT gateway, and an EKS cluster with
AL2023 arm64 managed node groups. `cluster up` needs `terraform` (1.10 or
later) or `tofu` on your PATH.

A cluster keeps out of the way of whatever else lives in the account:

- AWS names are `k8scmdr-<name>`. Every resource, node instances and
  volumes included, carries `k8scmdr.dev/{managed,cluster,owner}` plus the
  resolved tags.
- `spec.aws.accountId` is required. k8scmdr and Terraform
  (`allowed_account_ids`) refuse to run against any other account.
- Before recording anything, `cluster up` dry-runs launching a tagged node,
  so a tagging policy or a missing permission fails in seconds, not halfway
  through.
- k8scmdr always creates its own VPC; it never adopts an existing one.

Some defaults keep a dev cluster cheap:

- The control plane logs only its audit log to CloudWatch (who changed
  what, on a cluster several people share), kept for 7 days.
- Nodes reach S3, and with it ECR's image layers, through a VPC gateway
  endpoint rather than the NAT gateway, which charges per GB.

The kubeconfig holds no credential: it gets tokens from `aws eks get-token`.

### The API endpoint

The API's public endpoint is open only while it has to be, and only to the
address of whoever ran `cluster up` last: each run replaces the list, so an
address that ran it before is no longer let in, and `cluster up` prints who
is. Once a machine has joined the cluster's VPN, the API is reached through
the tunnel and the public endpoint closes (see [sharing.md](sharing.md)).
While the API answers through your tunnel, `cluster up` leaves the endpoint
closed. If it does not, `cluster up` opens it again to your address, which
is how you get back in when the VPN is broken, and closes it at the end once
the tunnel works.

To let other fixed addresses in as well, such as CI's, list them in the
Cluster file. EKS allows 40, yours included:

```yaml
metadata:
  name: dev
  annotations:
    k8scmdr.dev/api-allowlist: "192.0.2.0/24,198.51.100.7/32"
```

Removing `spec.vpn` while the endpoint stays closed would leave no way to
reach the API, so `cluster up` refuses it. Deactivate your tunnel and run
`cluster up` with `spec.vpn` still set to reopen the endpoint, then remove
it.

### Upgrading Kubernetes

Raise `spec.eks.version` one minor version at a time (EKS refuses to skip one)
and run `cluster up`. Terraform upgrades the control plane in place, then
replaces the nodes with the new version's AMI and moves the EKS add-ons to
the newest versions for it; the platform is reinstalled at the end. Each step
takes about 15 minutes.

Otherwise the add-ons (CoreDNS, kube-proxy, the VPC CNI, the Pod Identity
agent, the EBS CSI driver) stay where they are. The first apply takes the
newest version of each and k8scmdr records them in the cluster's
`k8scmdr.dev/addon-versions` annotation; every later `cluster up` passes
them back, so an unrelated change never restarts an add-on. A version
change clears them. CoreDNS updates keep k8scmdr's block in its Corefile.

With one node (`min: 1`), everything moves to the new node at once, the VPN
server included, so sandboxes and the tunnel are unreachable for about four
minutes in the middle (measured on 1.35 → 1.36 and 1.36 → 1.37). More
nodes spread the platform's pods, so less moves at once, but the VPN server
and the gateway run one replica each and still restart once.

### Testing failover

A node group's nodes sit in one availability zone by default, because
volumes cannot follow a pod to another zone. To test what happens when a
node or a zone goes away, spread a group across two:

```yaml
nodeGroups:
  - { name: general, instanceTypes: [m8g.xlarge], min: 2, max: 4, zones: 2 }
```

`zones: 2` needs `min: 2` or more, so each zone keeps a node for the volumes
made there. Give your workloads a required pod anti-affinity or a topology
spread across `topology.kubernetes.io/zone`; a preferred one lets every
replica land on one node.

### Node group size and disk

k8scmdr installs no node autoscaler: a group runs `min` nodes, and `max` is
a ceiling for later. Raise `min` and run `cluster up` to add nodes; k8scmdr
resizes the group through EKS before Terraform runs, because Terraform leaves
a group's current size alone once it exists.

Nodes get the AMI's 20 GiB root volume. Work that pulls many images or keeps
build caches (CI runners, Nix) fills that, and Kubernetes then stops
scheduling on the node (`disk-pressure`). Give such a group more:

```yaml
nodeGroups:
  - { name: runners, instanceTypes: [c8g.4xlarge], min: 4, max: 6, diskSize: 100 }   # GiB, gp3
```

Changing `diskSize` replaces the group's nodes one at a time.

### Teardown

`cluster down` takes things apart in the order that leaves nothing behind:

1. Every CloudNativePG and external-secrets object, with their operators
   still running to finalize them, until they are gone.
2. Every sandbox and other non-system namespace, then the operators'.
3. The platform's workloads, except the VPN, which still carries the API.
4. Every volume, waiting until the EBS volumes are gone.
5. The platform's namespace, VPN included.
6. A wait until the cluster's load balancers have left AWS, so Terraform
   can delete the VPC.
7. `terraform destroy`.

`cluster down` counts the sandboxes in the cluster first and refuses while
any remain, naming them. It writes the kubeconfig from the record on a
machine that has none. It refuses, too, when it cannot reach the cluster to
count them and empty it, such as when the record says the public endpoint is
closed and this machine's tunnel is down, rather than skip the teardown and
leave volumes and load balancers behind. `--force` overrides both; the
public DNS records k8scmdr made for `spec.gateway.public` are removed even
then. A cluster whose first apply failed before EKS made it has nothing to
empty, and goes without either check.

### Interrupted runs

Ctrl-C (or SIGTERM) during `cluster up` or `down` interrupts Terraform
gracefully: it finishes the operations in flight, saves its state and
releases its lock, which can take as long as the slowest operation (over ten
minutes for an EKS cluster). The record is then marked `Degraded` with the
cause. A second Ctrl-C stops k8scmdr at once, Terraform with it, and can
leave the lock behind. To recover, run the same command again. If Terraform
says the state is locked and no other run is working on the cluster, remove
the lock with the ID it prints, from the cluster's working directory, then
run the command again:

```sh
cd ~/.cache/k8scmdr/clusters/dev/tf   # ~/Library/Caches/k8scmdr/... on macOS
terraform force-unlock LOCK_ID
```

## The platform

After Terraform, `cluster up` installs a fixed platform layer with the Helm
SDK (no `helm` binary needed). Every chart is pinned in `internal/platform`.
`k8scmdr cluster bootstrap NAME` runs only this step again, without
Terraform.

| Release | What it does |
|---|---|
| cert-manager | Issues `*.<cluster>.<zone>` from Let's Encrypt (DNS-01) once `dns.zone` exists as a public Route53 zone in the account. Until then sandboxes get HTTP only. Only the platform's Issuer reaches Route53, as the IAM role `k8scmdr-<cluster>-acme`, which may write nothing but `_acme-challenge.<cluster>.<zone>`; cert-manager has no AWS role of its own, so an Issuer in another namespace gets no Route53 access. |
| zot | The in-cluster registry. Every node's containerd serves `registry.<cluster>.<zone>/…` from it, so pods use the same image name you pushed. Pushing needs no login unless `registry.pushAuth` is set; see [sharing.md](sharing.md#the-registrys-login). |
| the reaper | Deletes sandboxes whose lifetime has passed; see [sandboxes.md](sandboxes.md). |
| the VPN | With `vpn: {}`: WireGuard and DNS; see [sharing.md](sharing.md). |
| the gateway | None at first; see below. |
| the core | With `spec.core`: shared Postgres, NATS and Dex; see [projects.md](projects.md). |
| operators | With `spec.operators`: CloudNativePG, external-secrets; see below. |

The platform also adds a block to the cluster's CoreDNS that answers every
`*.<cluster>.<zone>` name with the gateway, so pods reach a sandbox, Dex or
the registry by the same HTTPS name as a laptop on the VPN.

NetworkPolicy is enforced: the VPC CNI add-on runs with
`enableNetworkPolicy`. (EKS leaves it off by default, and then accepts every
NetworkPolicy and ignores it.) The registry route takes request bodies up to
100 GiB, so large image layers push through the gateway.

k8scmdr's own NetworkPolicies admit only ingress it knows a caller for:

| Policy | Admits |
|---|---|
| `k8scmdr-sandbox`, in each sandbox's namespaces | The sandbox's own namespaces, the gateway (Portus's data planes and pods, Envoy's proxies), the VPN server and, to port 8000 (an instance's status), `cnpg-system`, so the CloudNativePG operator manages a sandbox's Postgres `Cluster`. `up` writes it before anything else is installed, and again in the namespaces the release made. Other sandboxes and other namespaces reach a sandbox through the gateway, by its hostnames. |
| `k8scmdr-core`, in `k8scmdr-core` | The core itself; the reaper, to Postgres, NATS and Dex's gRPC API; the gateway, to Dex's issuer; and, to Postgres and NATS, sandboxes' namespaces, the namespaces in `spec.access.namespaced` and `spec.coreClients`, and the VPN server. Dex's gRPC API has no authentication, so nothing else reaches it. |

- The kubelet's probes and `kubectl port-forward` are not filtered, so
  k8scmdr itself, which reaches the core through port-forwards, needs no
  rule.
- Full VPN peers reach Services through the VPN server, which masquerades,
  so they pass both policies as it does.
- Policies add up. A sandbox that must admit more, such as an admission
  webhook the API server calls, adds its own NetworkPolicy beside
  `k8scmdr-sandbox`.
- An app outside a sandbox that holds a tenant's credentials reaches
  Postgres and NATS only from a namespace listed in `spec.access.namespaced`
  or `spec.coreClients`. `spec.coreClients` opens the network only and
  grants no Kubernetes permissions. **Upgrading:** an app outside sandboxes
  that uses a tenant from `k8scmdr tenant create` from any other namespace
  loses its connection at the next `cluster up`; list its namespace in
  `spec.coreClients` before then.
- A sandbox deployed by an earlier k8scmdr gets its policy at its next `up`.
- The registry has no policy. Nodes pull through its NodePort, so their
  connections come from node addresses, which the VPC CNI takes from the
  same subnets as pods: a rule that admits the nodes admits every pod. Set
  `spec.registry.pushAuth` to stop pods pushing.

## Operators

A project may bring its own custom resources, such as a CloudNativePG
`Cluster` with two instances and failover, or an `ExternalSecret`. For that
the cluster needs the operator. Both are off until you set them, even to `{}`:

```yaml
spec:
  operators:
    cloudnativePG: {}      # CloudNativePG, in cnpg-system
    externalSecrets: {}    # external-secrets, in external-secrets; no namespace may use its stores until listed (below)
```

Run `cluster up` after you change it. Each chart is pinned in
`internal/platform`; `version:` under an operator picks another chart
version. The operators are installed after cert-manager and before the
gateway.

k8scmdr only manages an operator it installed: it labels its Helm releases
`k8scmdr.dev/managed=true`. If the cluster already runs one under the same
release name and namespace (`cnpg` in `cnpg-system`, `external-secrets` in
`external-secrets`), installed some other way, `cluster up` with that operator
on stops rather than take it over; uninstall it first, or leave the setting
off. With the setting off, k8scmdr leaves it, and its objects, alone.

A project that renders one of these kinds on a cluster without its operator
is refused before anything is installed. The message names the field to set:

```
the cluster does not serve postgresql.cnpg.io/v1 Cluster; set spec.operators.cloudnativePG on the cluster and run `k8scmdr cluster up`
```

### external-secrets and AWS

`externalSecrets` also gives the operator AWS access. Terraform creates an
IAM role and an EKS Pod Identity association for the `external-secrets`
service account. No keys are stored in the cluster. The role may read:

- Secrets Manager secrets named `k8scmdr/<cluster>/*`
  (`GetSecretValue`, `DescribeSecret`, `ListSecretVersionIds`);
- Parameter Store parameters named `/k8scmdr/<cluster>/*`
  (`GetParameter`, `GetParameters`).

Nothing else in the account is readable. This is the naming rule: **name a
secret `k8scmdr/<cluster>/<anything>`**, or the operator cannot see it. Keep
secrets in the cluster's region. A secret encrypted with your own KMS key also
needs a grant on that key; the default `aws/secretsmanager` key works as is.

The platform installs two `ClusterSecretStore` objects with no credentials,
so the AWS SDK's default chain finds the Pod Identity role
([ESO's AWS access guide](https://external-secrets.io/latest/provider/aws-access/)
describes this setup):

| Store | Reads |
|---|---|
| `aws-secrets-manager` | Secrets Manager, in the cluster's region |
| `aws-parameter-store` | Parameter Store, in the cluster's region |

Only the namespaces listed in `spec.operators.externalSecrets.namespaces`
may use the stores; an `ExternalSecret` in any other namespace cannot. With
none listed, no namespace can use them. Anyone who may create an
`ExternalSecret` in a listed namespace can read every `k8scmdr/<cluster>/*`
secret and parameter, not only their own, so list only namespaces whose
users may see all of them, and keep a secret that one of them must not see
out of the cluster's names.

```yaml
spec:
  operators:
    externalSecrets:
      namespaces: [shop, billing]
```

**Upgrading:** before k8scmdr limited the stores, every namespace could use
them. If you use external-secrets, list the namespaces whose `ExternalSecret`
objects use the stores before your next `cluster up`; that run adds the
limit, and from then on those objects in any namespace not listed stop
syncing.

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: db
spec:
  secretStoreRef: { kind: ClusterSecretStore, name: aws-secrets-manager }
  target: { name: db }
  data:
    - secretKey: password
      remoteRef: { key: k8scmdr/dev/app/db-password }   # cluster "dev"
```

### Turning one off

Remove it from the spec and run `cluster up`. k8scmdr uninstalls the operator,
its namespace and, for external-secrets, the IAM role. It refuses while any
object of the operator's kinds remains, and says which. It checks first,
before Terraform changes anything. Removing CloudNativePG would leave every
database cluster running with nothing to repair or fail it over. Removing
external-secrets deletes its CRDs, and with them every `ExternalSecret` and
the Secrets they made. Delete those yourself first. The two stores k8scmdr
installs do not count.

`cluster down` deletes these objects itself, before anything else, while the
operators can still finalize them. CloudNativePG's volumes go with their
clusters, and then with the rest of the cluster's volumes.

## AWS access for workloads

`spec.eks.podIdentities` gives a workload S3 access through EKS Pod Identity,
with no keys in the cluster. Each entry is one IAM role,
`k8scmdr-<cluster>-<name>`, that only its one service account can assume:

```yaml
spec:
  eks:
    podIdentities:
      - name: app-data
        namespace: app
        serviceAccount: app-data
        s3:
          read: [example-sample-data]       # list and get
          readWrite: [example-ci-cache]     # also put and delete
```

- S3 is the only access a role can have, and only on the buckets it names.
- Anyone who can create that service account in that namespace gets the role.
  The platform's own namespaces are refused, and so are k8scmdr's state
  buckets: any named `k8scmdr-state-*`, and the one in your k8scmdr config.
- A service account can have only one pod identity.
- The AWS SDKs find the credentials on their own: the pod gets
  `AWS_CONTAINER_CREDENTIALS_FULL_URI`. Restart pods that were already
  running when the association was made.
- Remove an entry and run `cluster up` to delete its role.

## Gateway

A cluster runs at most one Gateway API implementation, and starts with none:

1. `cluster up` makes a clean cluster.
2. Optionally, pick one now: `k8scmdr cluster gateway NAME portus|envoy`, or
   `spec.gateway.implementation`. `k8scmdr cluster gateway NAME` shows which
   one a cluster has.
3. Otherwise the first sandbox installs one: the one its Project names
   (`gateway: envoy`), else the one picked with `up --gateway` or in the
   TUI's form, else Portus. It is installed before anything is built.

After that, a sandbox whose Project names the other implementation is
refused. There is no second gateway, and no switching on a running cluster.

```yaml
spec:
  gateway:
    implementation: portus          # optional: install it with `cluster up`
    portus: { version: 0.6.1 }      # chart versions, for whichever it gets
    envoy: { version: 1.10.0 }
    api: { version: v1.7.0, channel: experimental }
```

- **Portus:** k8scmdr server-side applies the Gateway API CRDs first
  (pinned: v1.7.0 experimental, which Portus 0.6.1 is tested against).
- **Envoy:** its chart's own CRDs, unless `api` is set.
- `core.dex` serves Dex through the gateway, so a cluster listing it needs
  `gateway.implementation`.
- `clientCertificates`, `backendClientCertificate`, `public`,
  `portus.aiGateway` and `portus.idp` need `implementation: portus`, so
  `cluster up` installs them rather than whichever gateway the first sandbox
  picks. `validate` refuses them without it.
- Sandbox names resolve to a Service named `k8scmdr-gateway`, from the VPN,
  pods and `connect` alike: Envoy's own (EnvoyProxy fixes its name), or for
  Portus one the platform chart creates over its dataplane pods, since
  Portus names its Service after the Gateway's UID.

Nothing is exposed outside the cluster: a LoadBalancer Service would be a
public load balancer.

### Portus's AI gateway

Portus can also meter model and MCP traffic: its ledger records usage, and
its data planes serve `AIRoute`, `AIProvider` and `AIUsagePolicy` objects.
It is off until `spec.gateway.portus.aiGateway` is set, even to `{}`:

```yaml
spec:
  gateway:
    implementation: portus
    portus:
      aiGateway:
        ledgerClients: [myapp]          # namespaces that use the ledger
        webhook:                        # optional
          url: http://hub.myapp.svc:8080/portus/events
        jwtIssuers: [https://dex.dev.sbx.example.com]   # optional
```

- **The ledger** keeps its SQLite database on a 1Gi volume in
  `portus-system`.
- **`ledgerClients`** are the namespaces whose apps call the ledger: to mint
  API keys, read usage, or receive the webhook. k8scmdr copies the Secrets
  they need into each of them, under the same names, so nobody copies them by
  hand:

  | Secret | Key | What it is |
  |---|---|---|
  | `portus-gateway-ledger-admin` | `token` | The ledger's bearer token |
  | `k8scmdr-ledger-webhook` | `secret` | The webhook's HMAC key, when k8scmdr generates it |

  Each copy is labelled `k8scmdr.dev/ledger-copy=true`, and the next
  `cluster up` updates it. A namespace created after `cluster up` gets its
  copies on the next one. Removing a namespace from the list removes its
  copies. k8scmdr won't overwrite a Secret it didn't make, unless the data
  is the same.
- **The admin token can do everything:** read every tenant's usage, and mint
  and revoke every key. The ledger has no other token. A read-only or
  per-tenant token would have to come from Portus, so list only namespaces
  you trust with the whole ledger.
- **`webhook`** receives budget and refusal events, each signed with
  `x-portus-signature: sha256=<HMAC of the body>`. There is one per cluster.
  With no `secretName`, k8scmdr generates the key once, before Portus starts,
  and shares it with `ledgerClients`. To bring your own, set `secretName`
  (and `secretKey`, default `secret`), and create that Secret in
  `portus-system` before `cluster up`: the ledger doesn't start without it.
- **`jwtIssuers`** are the OAuth issuers whose tokens an AIRoute may accept.
- **The ledger's network:** k8scmdr owns a NetworkPolicy, `k8scmdr-ledger`
  in `portus-system`. It admits the data planes (from any namespace) and
  Portus's own pods on both ports. Pods in `ledgerClients` get the HTTP port,
  which serves usage reads and key administration. Both need the admin
  token; only `/metrics` is open.
  Don't add policies to `portus-system` yourself: one that misses a data
  plane stops metering, and the only sign is a warning in the data plane's
  log.
- **Watching the ledger link:** each data plane's `/metrics` (port 9090)
  shows whether it reaches the ledger. Alert on
  `proxy_ledger_connected{stream="keys"} == 0`, since that stream stays open
  even with no traffic. Also alert on a growing
  `proxy_ledger_pending_records`, which is usage that hasn't reached the
  ledger. `stream="usage"` reads 0 until the first report succeeds, so
  don't alert on it.
- **API versions:** Portus 0.6.1 stores its kinds as
  `portus-gateway.dev/v1beta1`. It still serves `v1alpha1`, with a
  deprecation warning, until a later Portus release drops it. Write
  `v1beta1`.
- Removing `aiGateway` turns it off on the next `cluster up`, and removes
  the copied Secrets. The CRDs and their objects stay, but nothing serves
  them.

Attach AIRoutes to the `sandboxes` Gateway, as for any route.

### Portus's OIDC provider

From Portus 0.7.0, Portus can run an OIDC provider, `portus-idp`. It serves
`IdentityProvider` and `OIDCClient` objects. It is off until
`spec.gateway.portus.idp` is set, even to `{}`. This k8scmdr pins an older
Portus, so pin a version that has it:

```yaml
spec:
  gateway:
    implementation: portus
    portus:
      version: 0.7.0      # the idp needs 0.7.0 or later
      idp: {}
```

- **It keeps** its sessions, authorization codes and tokens in SQLite on a
  1Gi volume in `portus-system`, on the cluster's default StorageClass.
- **An older version is refused:** `cluster up` stops with an error rather
  than install a Portus with no idp.
- **Removing `idp`** turns it off on the next `cluster up`. Helm deletes
  its volume, and the data on it. The CRDs and their objects stay, but
  nothing serves them.

### Client certificates

For apps whose clients log in with a certificate, such as workloads with
Kubernetes pod certificates, the HTTPS listener can ask each client for one.
Name the ClusterTrustBundles whose CAs it trusts:

```yaml
spec:
  gateway:
    implementation: portus
    clientCertificates:
      trustBundles: [myapp-workload-ca]   # ClusterTrustBundles; must exist
```

- **It is optional for clients:** one without a valid certificate still
  connects, and the app behind the route decides what needs one.
- **It applies to every hostname on port 443,** sandboxes included. A
  browser that holds client certificates may offer a picker on any of them.
- **k8scmdr copies the bundles** to the ConfigMap `k8scmdr-client-ca` in
  `k8scmdr-system`, the form Gateway API reads. Its reaper keeps the copy
  current, so a rotated CA reaches the gateway within a minute.
- **A missing or empty bundle** stops `cluster up` with an error, and the
  reaper keeps the last good copy, since a CA reference with no
  certificates would stop the gateway serving HTTPS.
- **It needs Portus and HTTPS** (`spec.dns`). Removing it turns it off on
  the next `cluster up` and deletes the copy.

### The gateway's own certificate, for backends

A backend served through the gateway can make sure the gateway is its
caller: the Gateways present a client certificate to every backend they
reach over TLS, and the backend checks it.

```yaml
spec:
  gateway:
    implementation: portus
    backendClientCertificate: {}
```

- **What to trust:** the CA in the ClusterTrustBundle
  `k8scmdr-gateway-client-ca`. Any pod can read it, or mount it with a
  `clusterTrustBundle` projected volume.
- **What to check:** the URI `spiffe://<cluster>/k8scmdr-system/gateway`,
  the certificate's only name. Both Gateways, `sandboxes` and `public`,
  present it.
- **Rotation:** cert-manager issues it from a CA of the cluster's own and
  renews it daily, with a new key each time. The CA lasts ten years and
  keeps its key when renewed, so the bundle stays valid; `cluster up`
  refreshes it.
- **Backends that ask for no certificate** ignore it, and plain HTTP
  backends never see it.
- **It needs Portus.** Removing it turns it off on the next `cluster up` and
  deletes the bundle.

### Public hostnames

Everything on the cluster is private by default: reachable over the VPN or
`connect`, and nowhere else. To let people without either reach one app,
name its hostnames and the namespaces whose routes may serve them:

```yaml
spec:
  gateway:
    implementation: portus
    public:
      hostnames:
        - name: shop                 # shop.<cluster>.<zone>
          namespaces: [shop]
        - name: peers                # optional: TLS ends at the app, not the gateway
          namespaces: [hub]
          tls: Passthrough
      sourceRanges: []               # optional: only these client CIDRs (up to 64)
```

- **A second Gateway, `public` in `k8scmdr-system`,** gets its own Portus
  data plane behind an internet-facing NLB. Only routes attached to it
  (`parentRefs: [{name: public, namespace: k8scmdr-system}]`) are reachable
  from outside. Routes on `sandboxes` stay private, even for the same
  hostname, so you choose path by path what is public.
- **Each hostname has its own listener,** which takes routes only from the
  namespaces listed for it. Names are unique.
- **`tls: Passthrough`** hands the connection to the app still encrypted, for
  an app that presents its own certificate or checks client certificates
  itself. The listener is `tls-<name>`, a TLS listener on 443 that takes only
  TLSRoutes and picks the route by SNI alone; it never decrypts. Without it
  (`Terminate`, the default) the listener is `https-<name>`, ends TLS with
  the cluster's wildcard certificate and takes HTTPRoutes. Both share the
  one NLB and its `sourceRanges`.
- **k8scmdr adds a CNAME** for each name in the cluster's public zone,
  pointing at the NLB, and removes the ones it made when a name is dropped or
  the cluster goes down. It lists them in `status.publicRecords`. VPN users and
  pods still reach the private gateway: their DNS answers before the public
  zone does.
- **Nothing authenticates for you.** The public route reaches the app as it
  is. Expose only an app that signs people in itself, and only the paths it
  needs, including its sign-in flow's.
- **It needs Portus and HTTPS** (`spec.dns`). Removing `public` removes the
  Gateway, the NLB and the records on the next `cluster up`.

### Apps outside sandboxes

The shared Gateway is the only way in, for sandboxes and for anything you
deploy into a cluster by hand. A chart or kustomization that brings its own
Gateway or LoadBalancer Service needs those parts turned off; attach its
routes to the shared Gateway instead:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: { name: hub, namespace: myapp }
spec:
  parentRefs:
    - { name: sandboxes, namespace: k8scmdr-system, sectionName: https }
  hostnames: [hub.dev.sbx.example.com]
  rules:
    - backendRefs: [{ name: hub, port: 8080 }]
```

- The Gateway is `k8scmdr-system/sandboxes`. Its listeners are `http`, and
  `https` once the cluster has its wildcard certificate. Either accepts
  routes from every namespace.
- The certificate covers `*.<cluster>.<zone>`, one label deep: name hosts
  `<something>.<cluster>.<zone>`.
- Those names resolve from a machine on the VPN and, through CoreDNS, from
  pods. An app can be an OIDC issuer that the browser and the pods both
  reach at the same HTTPS URL.
- Sandbox names share that space. `up` refuses a sandbox whose routes claim
  a hostname another namespace's route already holds, so pick hostnames
  that are not likely sandbox names.

To deploy such an app with a kubeconfig that can change only its own
namespaces, give it a namespaced identity; see
[Tenants outside sandboxes](sharing.md#tenants-outside-sandboxes).

`k8scmdr cluster env NAME` prints the `KUBECONFIG`, `AWS_PROFILE` and
`AWS_REGION` for working on a cluster by hand. The EKS cluster, and its
kubectl context, is `k8scmdr-<name>`.

### OIDC issuers inside the cluster

An OIDC issuer URL must be https, and the same URL must work for browsers
and for pods, because a token's `iss` is compared as a string. Route the
issuer through the `sandboxes` Gateway and use its public name everywhere:

- Pods resolve `*.<cluster>.<zone>` to the gateway (k8scmdr adds that to
  CoreDNS), so `https://auth.<cluster>.<zone>` from a pod reaches the same
  route a laptop on the VPN does. The cluster's wildcard certificate is
  valid on both paths, with no extra trust bundle.
- `core.dex` is this pattern already: `https://dex.<cluster>.<zone>`.
- Your own Dex (or another issuer): give it an HTTPRoute on `sandboxes`,
  section `https`, and set its issuer to that URL. Don't use the Service's
  `http://…svc` name as the issuer; it is not https, and browsers can't
  reach it.

### Health probes on mTLS ports

The kubelet probes from the node, with no client certificate, so a probe
on a port that requires mTLS fails the handshake. The server then logs an
error on every probe. Serve health on a separate plain port instead:

- Listen on a second port, such as `8081`, with only `/healthz` and
  `/readyz`, and point `livenessProbe` and `readinessProbe` at it.
- Don't put that port in a Service or a route. NetworkPolicies don't block
  the kubelet's probes, so a default-deny policy needs no rule for it.
- For a gRPC server, a `grpc` probe on the plain port works the same way.

## Without the VPN

`cluster connect` reaches a cluster's sandboxes and registry through
port-forwards, until Ctrl-C. It needs the API, so it works while the public
endpoint is open or through the tunnel.

```sh
k8scmdr cluster connect dev    # runs until Ctrl-C, and prints:
#   Sandboxes  http://<name>.dev.localhost:8080  →  <name>.dev.<zone>
#   Registry   push localhost:5055/<repo>:<tag>
#              pods pull registry.dev.<zone>/<repo>:<tag>
```

Browsers and curl send `*.localhost` to 127.0.0.1, so no DNS or
`/etc/hosts` entry is needed. `connect` rewrites the Host header to the real
name, so HTTPRoutes only use `<name>.<cluster>.<zone>`. Forwards reopen when
a gateway or registry pod is replaced. It is plain HTTP, on port 5055
because macOS's AirPlay receiver holds 5000.
