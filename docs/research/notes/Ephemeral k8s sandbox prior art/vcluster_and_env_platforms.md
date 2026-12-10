# vcluster and ephemeral-environment platforms: prior art for k8scmdr

Research date: 2026-12-08. Search budget: about 16 calls. Primary sources are vcluster.com and okteto.com docs plus GitHub issues. Secondary sources are blogs, some vendor-written, and are labelled as such. No r/kubernetes or HN threads turned up in search results, so community sentiment comes from blogs only.

## vcluster: can it be k8scmdr's "isolated mode"? (startup, overhead, host-service networking, CRD/operator/webhook gotchas, PVCs, licensing, sleep/auto-delete)

### Takeaway
vcluster (OSS) gives each sandbox its own API server inside one host namespace. Startup takes tens of seconds and the control plane idles at about 200 MB RAM. Host services can be mapped in by declaration through `networking.replicateServices.fromHost`, which fits the "shared" dependency mode well. The catches are licensing and syncing:
- Auto sleep / sleep mode is an Enterprise (paid) feature.
- Auto-delete is Platform-only.
- Custom-resource syncing, sync patches and embedded etcd need at least the Free Platform connection, not pure OSS.
- Every new host Kubernetes version risks syncer breakage (an EKS 1.34/1.35 issue appeared in 2026).

For a prototyping tool that is 80% isolated, vcluster suits a third, "cluster-scoped" mode (charts that ship CRDs, operators or webhooks). It is overkill as the default isolated mode.

### Cited Findings
**Versions / currency**
- Latest release found: vCluster Platform v4.11 + vCluster v0.36, changelog dated July 21, 2026 ("operating tenant clusters at scale"). — [Loft changelog](https://loft.featurebase.app/en/changelog/vcluster-platform-v411-vcluster-v036-operating-tenant-clusters-at-scale)
- Thoughtworks Tech Radar (page dated Nov 2026) places vCluster in "Trial". — [Thoughtworks Radar](https://www.thoughtworks.com/radar/platforms/vcluster)
- Recent docs call virtual clusters "tenant clusters" (pages titled "Sleep tenant clusters", "Pause and resume a tenant cluster"). — [vcluster docs: sleep](https://vcluster.com/docs/vcluster/key-features/sleep)

**Startup time and resource overhead** (no official benchmark found)
- A practitioner blog describes a "lightweight k3s API server and SQLite database inside a single pod. Startup time is under 20 seconds, and idle memory footprint is ~180 MB RAM", plus "<50ms latency to workload scheduling" (anecdote). — [DEV: ephemeral envs in 20s with vcluster & Argo CD](https://dev.to/controlplanelab/stop-using-shared-staging-how-to-spin-up-ephemeral-kubernetes-environments-in-20-seconds-with-387d)
- A FinOps guide says the control plane is "often under 200MB of RAM". — [Cloudatler](https://cloudatler.com/blog/ephemeral-environments-cost-management-a-technical-finops-guide)
- A 2026 preview-env article says vcluster provisioning takes "tens of seconds" versus seconds for a namespace, plus a control plane and syncer per preview. It reserves vcluster for platform/operator repos. — [Amoniac, "Preview Environments in 2026"](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request) (page metadata says Dec 2026, byline says Jul 2025: date conflict)
- A vendor cost breakdown (zop.dev) puts vcluster pod overhead at $0.80 of an ~$11 per-environment total. It assumes spot instances and a 3-hour average lifetime. — [zop.dev](https://zop.dev/resources/blogs/ephemeral-preview-environments-200-clusters-11-dollars)
- A Qovery comparison (vendor-written by Qovery's CEO, Sep 2026, updated Nov 2026) lists for vcluster: no PR trigger, so you script the lifecycle; per-vcluster DB and secrets are yours to build; extra control-plane overhead per env. — [Qovery](https://www.qovery.com/blog/per-pull-request-ephemeral-kubernetes-environments-tools-compared)
- Isolation is not hard isolation: pods share the host kernel. Kata is suggested for untrusted workloads. — [DEV: Stop Using Shared Staging](https://dev.to/controlplanelab/stop-using-shared-staging-how-to-spin-up-ephemeral-kubernetes-environments-in-20-seconds-with-387d)

**Reaching host-namespace services (the "shared" dependency mode)**
- `networking.replicateServices.fromHost` maps a host Service (e.g. in `my-host-namespace`) to a virtual Service (`my-virtual-service` in `my-virtual-namespace`). Pods in the vcluster reach it as `my-virtual-service.my-virtual-namespace`. Removing the entry deletes the virtual Service. — [vcluster docs: replicate services](https://vcluster.com/docs/vcluster/vcluster-yaml/networking/replicate-services)
- Limitations of this mapping:
  - Kubelet image pulls are not covered.
  - Cross-namespace replication needs extra RBAC for the vcluster service account on the target namespace.
  - `toHost` (exposing a virtual Service on the host) behaves differently on cleanup: removing a toHost mapping does not delete the host Service, per a 2026 third-party guide.
  - Sources: [vcluster docs](https://vcluster.com/docs/vcluster/vcluster-yaml/networking/replicate-services); [OneUptime guide (2026-08, targets v0.36)](https://oneuptime.com/blog/post/2026-08-21-map-host-cluster-service-into-vcluster/view)
- Config keys differ between doc versions: older pages have only `from`, newer ones have `from`/`to`. Pin a vcluster version. — [v0.33 docs](https://www.vcluster.com/docs/vcluster/0.33.0/configure/vcluster-yaml/networking/replicate-services) vs [v0.36 docs](https://vcluster.com/docs/vcluster/0.36.0/configure/vcluster-yaml/networking/replicate-services)

**CRD / operator / webhook gotchas**
- Issue #3578 (2026): on EKS hosts running Kubernetes 1.34/1.35, vcluster failed to sync objects. Pods in the cert-manager namespace hit an immutable `status.qosClass` error and resource-version conflicts. This matters for k8scmdr because we target EKS. — [loft-sh/vcluster#3578](https://github.com/loft-sh/vcluster/issues/3578)
- Issue #1527 (older, 2023–24): generic CRD sync from host broke in 0.19.0-beta.1 and was fixed in 0.19.0 final. It shows CRD sync has regressed between releases. — [loft-sh/vcluster#1527](https://github.com/loft-sh/vcluster/issues/1527)
- vcluster-plugins #41 (older): the cert-manager plugin crash-looped because its SA could not list `issuers` cluster-wide. Syncing CRs needs host-side cluster-scoped RBAC that a locked-down namespace tenant may lack. — [loft-sh/vcluster-plugins#41](https://github.com/loft-sh/vcluster-plugins/issues/41)
- Custom resource syncing and sync patches are "Free" tier features, which require a Platform connection, not OSS. — [vcluster docs: OSS vs Free](https://vcluster.com/docs/vcluster/introduction/oss-vs-free)

**Storage / PVC syncing**
- PVC sync to host is on by default (`sync.toHost.persistentVolumeClaims.enabled`, with `.patches`). It is supported when the control plane runs as a container with shared nodes. That docs page does not cover StorageClass `fromHost`, PV naming or deletion behaviour. — [vcluster docs: PVC sync](https://vcluster.com/docs/vcluster/configure/vcluster-yaml/sync/to-host/storage/persistent-volume-claims)
- Recreated pods lose temporary filesystem data and may get new IPs after sleep/wake. — [vcluster docs: sleep](https://vcluster.com/docs/vcluster/key-features/sleep)

**Licensing (OSS vs Free vs Enterprise)**
| Tier | Features |
|---|---|
| OSS (no licence, no Platform connection) | Isolated control planes, resource syncing, multiple backing stores |
| Free (needs Platform connection) | Embedded etcd, Private Nodes, custom resource syncing, sync patches, HostPath Mapper |
| Enterprise (Dev/Prod/Scale) | Sleep mode (Auto Sleep), external databases, SSO, audit logging, FIPS |

- Source: [vcluster docs: OSS vs Free](https://vcluster.com/docs/vcluster/introduction/oss-vs-free); [free vs enterprise](https://vcluster.com/docs/platform/free-vs-enterprise)
- The docs conflict on sleep. The "next" docs label sleep mode Enterprise and "intended for pre-production", with limitations when standalone. The native vcluster.yaml sleep launched in v0.22 (Feb 2025) as experimental, without control-plane sleep. — [v0.22 changelog](https://loft.featurebase.app/en/changelog/vcluster-v022-native-sleep-mode-and-cert-manager-integration); [sleep-mode config](https://vcluster.com/docs/vcluster/configure/vcluster-yaml/sleep-mode)

**Sleep mode and auto-delete**
- **Standalone auto sleep:**
  - The control plane stays up.
  - Deployments, StatefulSets, ReplicaSets and RCs scale to 0. DaemonSets are parked with a non-matching nodeSelector.
  - Controller-less pods are deleted and not restored.
  - Specific workloads, such as an ingress controller, can be exempted.
- **Platform-managed sleep:**
  - Can also sleep the control plane and blocks new pods.
  - Recreates controller-less pods on wake.
  - Adds platform-proxied activity detection, web-routing integrations, and auto-delete.
- **Wake triggers:**
  - API requests (through the Platform, or to the standalone API)
  - Ingress / Istio / Gateway API traffic. Gateway API needs a controller that supports `HTTPRoute` request mirroring.
  - A wake schedule
  - Manual wake or CLI connect
- Source for all three: [vcluster docs: sleep](https://vcluster.com/docs/vcluster/key-features/sleep)
- Auto-delete appears only as a Platform-managed capability. The page gives no details on its behaviour. — [vcluster docs: sleep](https://vcluster.com/docs/vcluster/key-features/sleep)

### Inferences
- **Isolated mode on EKS:** k8scmdr should not use vcluster as the default "isolated" mode. Deploying a dependency's Helm chart into the sandbox namespace costs seconds and no extra control plane. vcluster earns its ~20 s and ~200 MB only when a chart installs CRDs, ClusterRoles, webhooks or operators that would collide across sandboxes. Offer it as `spec.isolation: vcluster`, or select it automatically when a chart renders cluster-scoped kinds.
- **Isolated mode on k3s:** on the k3s-on-EC2 backend, a whole cluster already belongs to the sandbox, so vcluster adds nothing there.
- **Shared mode:** `replicateServices.fromHost` matches our per-dependency "shared" choice closely. k8scmdr could generate those entries from the sandbox YAML (dependency X shared means map `X.core-ns` to `X.default` inside the vcluster). Charts keep using in-cluster DNS names unchanged.
- **Stay on pure OSS:** that means no CR syncing, no sleep and no auto-delete. k8scmdr would implement TTL/sleep itself, by scaling workloads plus the vcluster StatefulSet to 0. That is easy, and the same code works for plain namespaces.
- **EKS upgrades:** issue #3578 suggests pinning the vcluster version and testing it against each EKS upgrade.
- **Default distro (unverified in this pass):** the vcluster "distro" defaults have shifted over versions (k3s to k8s, SQLite to embedded etcd). Pin the distro and backing store explicitly in our generated `vcluster.yaml` so behaviour does not change on upgrade.

### Gaps
- No official or independent startup-time benchmark for v0.3x. The ~20 s / ~180 MB figures are single-blog anecdotes.
- arm64 support for vcluster images was not checked in this pass. Verify on Graviton before committing.
- Not fetched:
  - Default name translation for synced pods (host name format)
  - Whether Ingress, NetworkPolicy and StorageClass are synced by default
  - Whether `sync.fromHost.storageClasses` exists in OSS
  - What happens to host PVs when a vcluster is deleted
- Webhook semantics were not verified: whether admission webhooks inside a vcluster apply to synced host pods (believed not; they act only on virtual API objects).
- Pricing figures for Enterprise tiers were not retrieved ([pricing page](https://vcluster.com/pricing) exists).

## How Okteto, Garden and DevSpace model an environment config (fields, TTL/cleanup, naming, ownership, quotas)

### Takeaway
All three describe an environment as one repo-level YAML, built from the same pieces:
- build images
- deploy (Helm/kubectl commands)
- dependencies on other repos, with `depends_on` / `wait` ordering
- dev-mode sync/forward
- a destroy hook for out-of-cluster resources

Okteto has the most complete lifecycle model: sleep after 3 h idle, delete 14 days later, a `persistent` label to opt out, and Divert for shared-plus-overlay routing. Garden ties cleanup to a paid cloud agent. DevSpace is the plainest file-driven model, but its 2026 maintenance status is unclear.

### Cited Findings
**Okteto manifest (`okteto.yml`)** — [Okteto manifest reference](https://www.okteto.com/docs/reference/okteto-manifest/)

| Field | Contents |
|---|---|
| `name` | Defaults to the git repo name |
| `icon` | Top-level metadata |
| `build` | Per image: `context`, `dockerfile`, `target`, `args`, `secrets`, `depends_on`, `image` |
| `dependencies` | Per entry: `repository`, `manifest`, `branch`, `variables`, `wait`, `timeout`, `depends_on` |
| `deploy` | Commands (helm/kubectl), optionally run remotely via `image`/`remote`; `compose`; `divert` |
| `dev` | `sync`, `forward`, `command`, `image`, `persistentVolume` for `okteto up` |
| `test` | `image`, `commands`, `depends_on`, `artifacts`, `caches` |
| `destroy` | Commands for resources outside the namespace. In-namespace k8s resources from `deploy` are removed automatically. |
| `external` | Out-of-cluster links (dashboards, cloud services) with `endpoints`, `notes`, `icon` |

- **Dependency semantics:**
  - Deployed in parallel, ordered by `depends_on`.
  - `wait: true` blocks `deploy` until the dependency chain is healthy.
  - `wait: false` runs alongside, and its failure does not fail the deploy.
  - Cycles, self-references and unknown names are rejected at load.
- **Okteto GC defaults:** sleep period 3h, delete period 14 days. Version differences:
  - Current docs: deletion counts from entering sleep. If sleep is disabled, it counts from the last update. — [Okteto cleanup docs](https://www.okteto.com/docs/admin/cleanup)
  - v1.34: namespaces are deleted once they have been asleep longer than the delete period. — [v1.34](https://www.okteto.com/docs/1.34/admin/cleanup/)
  - The older Cloud starter plan said 15 days of inactivity. — [starter plan](https://www.okteto.com/docs/1.4/cloud/starter-plan/)
  - The sources conflict on where the 14-day clock starts.
- **Personal namespaces** are never deleted, but their unused resources are GC'd. PVCs in personal namespaces are not deleted by GC. — [Okteto v1.35 cleanup](https://www.okteto.com/docs/1.35/admin/cleanup/)
- **Opt-out:** the namespace label `dev.okteto.com/persistent` or an Admin Dashboard toggle exempts a namespace from GC. — [Okteto cleanup](https://www.okteto.com/docs/admin/cleanup)
- **Okteto Divert** — [Okteto Divert docs](https://www.okteto.com/docs/core/divert/)
  - A Shared Namespace runs the full app, redeployed by CI. An Overlay Namespace deploys only the changed services and their DBs.
  - Requests with the `baggage: okteto-divert=<namespace>` header route to overlay services. Everything else goes to shared.
  - Every service, including queue consumers, must propagate the header.
  - Divert does not split databases (Data Cloning from Volume Snapshot covers that) or brokers such as Kafka, RabbitMQ and SQS (Queue Splitting covers those).
  - Needs a GAMMA-compatible mesh in the shared namespace.
  - Recommended above roughly 30–50 services.

**Garden (`project.garden.yml`)**
- Each environment sets `defaultNamespace`. By default the k8s namespace is `<project name>-<Garden namespace>`. Set `namespace: ${environment.namespace}` on the kubernetes provider to align them. — [Garden namespaces guide](https://docs.garden.io/guides/namespaces); [project config reference](https://docs.garden.io/reference/project-config)
- **Automatic Environment Cleanup (AEC):**
  - An `aec` block on an environment cleans up or pauses environments after inactivity or on a schedule.
  - Inactivity means no logged-in Garden command has used the namespace for longer than the configured duration.
  - Requires Garden Cloud login and an in-cluster agent.
  - Source: [Garden AEC docs](https://docs.garden.io/using-garden-with/kubernetes/automatic-environment-cleanup); [Garden Cloud AEC guide](https://cloud.docs.garden.io/guides/automatic-environment-cleanup)

**DevSpace (`devspace.yaml`)**
- **Profiles:** applied with `-p`; `--profile-parent` chains them. v5.18 added automatic profile activation based on namespace, kube context or custom commands. — [DevSpace v5.18.0-rc.0 release](https://github.com/devspace-sh/devspace/releases/tag/v5.18.0-rc.0)
- **Dependencies:** git repo or local path. They run in parallel, before images and deployments. — [DevSpace dependencies docs](https://devspace-docs.netlify.app/docs/configuration/dependencies)
- **Deployments:** run sequentially in file order (4.x docs, old). — [DevSpace 4.x deployments](https://devspace-docs.netlify.app/docs/4.x/configuration/deployments/basics)
- **v6 changes:** introduced Pipelines with breaking changes. Dependencies are now purged after deployments, and profile switching was replaced by activation. — [v6.0.0-beta.6](https://github.com/loft-sh/devspace/releases/tag/v6.0.0-beta.6); [discussion #2108](https://www.Github.com/devspace-sh/devspace/discussions/2108)

### Inferences
**Fields to copy into the k8scmdr `Sandbox` spec**
- `dependencies[]` with `name`, `chart`/`repository`, `values`, `depends_on`, `wait`, `timeout`, plus our own `mode: shared|isolated`.
- `destroy` hooks for external resources (S3 buckets, DNS records).
- An `external[]` list of links to show in the TUI status view.
- `ttl` / `sleepAfter` / `deleteAfter` fields, with a `persistent: true` escape hatch stored as a label, as Okteto does.

**Lifecycle**
- Default to Okteto's split: sleep after a few hours idle, delete N days after sleeping.
- Keep PVCs on sleep.
- Count activity from k8scmdr commands plus API/ingress hits, as Garden does. This only needs a `lastActivity` annotation that the TUI bumps.

**Naming**
- Garden's `<project>-<namespace>` naming and DevSpace's auto profile activation by kube context both point to deterministic namespace names such as `sbx-<owner>-<name>`, plus owner labels.

**Divert**
- Divert is the more advanced version of our "shared vs isolated" split. Without header propagation, our shared mode is DNS-level only: an isolated service calls a shared one, but shared services never call back into the sandbox. That is acceptable at 80% isolation. Document it.

### Gaps
- Okteto namespace naming rules, ownership/sharing model and per-namespace quotas were not fetched (the Okteto namespaces page exists: [okteto.com/docs/core/namespaces](https://okteto.com/docs/core/namespaces)).
- The exact Garden `aec` field names and duration syntax were not retrieved.
- DevSpace's maintenance status as of late 2026 is unconfirmed. Garden's corporate/product status in 2026 was not checked.

## Common failure modes of namespace-per-PR / namespace-per-sandbox

### Takeaway
The recurring failures are:
- cluster-scoped objects (CRDs, ClusterRoles, webhooks) colliding, where the last sync wins
- namespace-bound secrets (SealedSecrets) not decrypting in a new namespace
- per-env TLS issuance hitting Let's Encrypt limits
- runaway workloads without quotas
- shared databases mutated by one PR's migration
- orphans when the teardown path never runs
- namespaces stuck in Terminating on finalizers

### Cited Findings
- **Cluster-scoped objects:** a namespace does not contain CRDs, cluster RBAC or webhooks. "The second one to sync wins." — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)
- **CRD and operator changes:** if a PR bumps a CRD version, changes an operator, adds an admission webhook or changes cluster RBAC, concurrent previews overwrite each other. Use a stronger boundary, such as a vcluster. — [cloudrps](https://cloudrps.com/blog/preview-environments-kubernetes-pr-deployments/); [infrastackreview](https://infrastackreview.com/posts/preview-environments-for-pull-requests-on-kubernetes)
- **SealedSecrets:** a SealedSecret sealed for `preview-pr-811` will not decrypt in `preview-pr-812`. The sync shows green while the pod crash-loops on a missing env var. Fix by generating secrets at provision time, or by re-sealing per env. — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)
- **Certificates:** Let's Encrypt allows 50 certs per registered domain per week and 300 new orders per account per 3 h. About a dozen previews a day can hit the weekly cap. Fix with one wildcard cert via DNS-01, plus external-dns. — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)
- **Shared databases:** one PR's migration changes the schema under every other PR. Schema-per-PR on a shared instance is unreliable for query-plan testing. The suggested fix is a DB per PR restored from an anonymised snapshot, with a concurrency cap (the article contradicts itself on this). — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)
- **Guardrails:** ResourceQuota, LimitRange and default-deny NetworkPolicy per namespace. Deny cluster-scoped creates to preview service accounts. — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request); [angri-tech](https://angri-tech.org/en/blog/ephemeral-kubernetes-namespaces-for-pull-request-previews)
- **Stuck Terminating:**
  - A namespace stuck in Terminating usually has a blocking finalizer.
  - Investigate before stripping finalizers. Stripping them can skip the cleanup of external infrastructure.
  - Never treat "no matching namespace" as sole authorisation to delete a cloud resource.
  - Sources: [OneUptime: cleanup with expiry rules (2026-11)](https://oneuptime.com/blog/post/2026-11-20-cleanup-preview-environments-ttl-owner-extensions-orphan-sweeps/view); [OneUptime: self-cleaning per-PR infra (2026-08)](https://oneuptime.com/blog/post/2026-08-14-per-pull-request-infrastructure-environments/view)
- **Controller design (preview-environment-controller):**
  - Never removes namespace finalizers.
  - Keeps preview records in a separate control namespace, and rejects a preview placed in its own target namespace, to avoid a deletion deadlock.
  - Source: [dsouzae/preview-environment-controller](https://github.com/dsouzae/preview-environment-controller)
- **Orphan sweeps:** run a scheduled reconciler or TTL sweep for envs whose close workflow never ran. One example deletes namespaces labelled with a PR number that are older than a TTL, with 7 days a common start. — [OneUptime 2026-11](https://oneuptime.com/blog/post/2026-11-20-cleanup-preview-environments-ttl-owner-extensions-orphan-sweeps/view)
- **Data in previews:** previews without data go unused (no figure given). — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)

### Inferences
**Before install**
- Run `helm template` and reject or flag any cluster-scoped kinds: CustomResourceDefinition, ClusterRole, ClusterRoleBinding, (Validating|Mutating)WebhookConfiguration, PriorityClass, StorageClass, IngressClass, Namespace.
- Also grep rendered output for hardcoded `namespace:` values that differ from the target.
- This is the main correctness check for "isolated" mode, and the trigger for escalating to vcluster or k3s.

**Teardown**
- Delete in order: `helm uninstall` each release, then run destroy hooks, then delete the namespace.
- Watch for Terminating longer than N minutes and show the blocking finalizers in the TUI (`kubectl get ns -o json` `.status.conditions`). Don't force-strip finalizers by default.
- Keep sandbox records outside the sandbox namespace: a ConfigMap/CRD in a `k8scmdr-system` namespace, or local state. Teardown must never depend on objects inside the namespace being deleted.

**Labels and sweeps**
- Label every namespace with `k8scmdr.io/owner`, `k8scmdr.io/sandbox`, `k8scmdr.io/expires-at`.
- A sweeper (CronJob, or on TUI start) handles orphans.
- For k3s-on-EC2, tag the EC2 instance with the same keys and sweep with the same logic. EC2 orphans cost real money.

**Defaults**
- Apply ResourceQuota and LimitRange by default, sized for arm64 node pools.

**TLS**
- Use the existing Tailscale path or a wildcard cert, never per-sandbox ACME.

### Gaps
- No first-party postmortems from large companies were retrieved. The sources are blogs, two of them vendor content-marketing (OneUptime, Qovery), and some 2026-dated blogs may be AI-assisted. Treat their numbers as indicative.

## Newer entrants and UX patterns worth stealing (Uffizzi, Bunnyshell, Release, Shipyard, Signadot)

### Takeaway
The market has split in two:
- **Full-copy per PR:** Bunnyshell, Release, Shipyard, Uffizzi, vcluster.
- **Shared baseline plus routed overlays:** Signadot, Okteto Divert.

Shipyard was reportedly acquired by StackGen in Sept 2026, which is unverified. Uffizzi's last visible activity is 2023. The UX patterns worth stealing are:
- sleep/wake on traffic
- external links per env
- one env file covering Helm and other IaC
- persistent opt-out
- visible TTL

### Cited Findings
- **Signadot:** sandboxes share one cluster, and each deploys only the services a change touches. It suits apps with many services. — [Signadot guide (2026, vendor)](https://www.signadot.com/guide-to-ephemeral-environments-kubernetes/)
- **Full-copy vendors:** Bunnyshell, Release and Shipyard copy the full app per PR. Release targets "full-stack previews of applications small enough to copy". — [Release comparison (vendor)](https://release.com/comparison); [Release vs Signadot](https://release.com/comparison/signadot)
- **Bunnyshell:** one `bunnyshell.yaml` covers Helm, Terraform, Docker Compose and k8s manifests. You bring your own test runner. — [lilachbullock review](https://www.lilachbullock.com/best-ephemeral-environment-tools/)
- **Bunnyshell (Qovery's view):** a subscription plus your own cloud cost. It connects to a cluster you still operate, and the control plane is vendor-run. — [Qovery (vendor)](https://www.qovery.com/blog/per-pull-request-ephemeral-kubernetes-environments-tools-compared)
- **Shipyard:** builds envs from Docker Compose. Reported acquired by StackGen in Sept 2026 (aggregator sources only, unverified). — [getautonoma](https://getautonoma.com/blog/ephemeral-environments-per-pr-with-testing); [zipdo](https://zipdo.co/best/ephemeral-software/)
- **Uffizzi:** docs describe three env types (virtual clusters, dev clusters, compose). Its status page and blog show 2023 content only. A free tier with 2 concurrent envs was mentioned in older listings. No shutdown notice was found, but there is no evidence of 2025–26 activity. — [Uffizzi core concepts](https://docs.uffizzi.com/core-concepts/ephemeral-environments); [Uffizzi status](https://www.uffizzi.com/status); [GitHub](https://www.github.com/UffizziCloud/uffizzi)
- **Uffizzi handbook:** has a "Do's and Don'ts of Ephemeral Environments" page (not fetched). — [Uffizzi handbook](https://docs.uffizzi.com/handbook/dos-and-donts)
- **Sleep/wake UX (vcluster):** wake on ingress or Gateway traffic, API access, schedule or CLI connect; exempt the ingress controller so it can receive wake traffic. — [vcluster sleep](https://vcluster.com/docs/vcluster/key-features/sleep)
- **External links (Okteto):** the `external` section with `endpoints`, `notes` and `icon` surfaces dashboards and links per env in the UI. — [Okteto manifest](https://www.okteto.com/docs/reference/okteto-manifest/)
- **Preview URLs:** a per-env hostname under a dedicated subdomain, plus an auth proxy that rewrites OAuth redirects so one registered redirect URL serves all previews. — [Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)

### Inferences
**TUI status view**
- One row per sandbox: owner, backend (EKS-ns / vcluster / k3s-EC2), phase, TTL countdown, last activity, per-dependency mode (shared or isolated), health.
- Drill-down: per-release Helm status, failing pods, blocking finalizers.
- Keys: `e`xtend TTL, `s`leep / `w`ake, `p`ersist, `d`elete, `o`pen URL, `y`ank share link.

**Sharing**
- A Tailscale MagicDNS hostname per sandbox ingress acts as a free "preview URL".
- Sharing a sandbox can be as simple as copying its YAML: the spec is the share link, a reproducible environment.

**Sleep**
- Implement sleep as "scale all Deployments/StatefulSets to 0 and record replicas in an annotation". This is what vcluster's standalone sleep does, and it works the same for plain namespaces.
- Wake from the TUI explicitly. Wake-on-HTTP needs a proxy and is probably not worth it at prototype scale.
- For k3s-on-EC2, sleep = stop the instance (EBS persists) and wake = start it. Cheaper and simpler than anything in-cluster.

### Gaps
- Release.com's and Bunnyshell's 2026 product state was not verified beyond vendor pages.
- The Shipyard acquisition is unconfirmed by a primary source.
- No independent cost or performance comparisons among these vendors were found.
