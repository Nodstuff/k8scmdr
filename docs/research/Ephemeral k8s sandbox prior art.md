# Borrow from main, isolate writes, own cleanup

Prior art supports k8scmdr's design. No existing tool combines all its choices: a namespace in a shared EKS cluster, a per-dependency shared/isolated choice, an in-cluster registry, a data mode per database, and a CRD-shaped file. Each piece has a proven precedent, and each has a known way to fail. The Tailscale question has a clean answer. **IT does not need to approve each sandbox hostname or device, provided they make one policy change up front.** That change covers tag owners, `autoApprovers.services`, and an OAuth client or workload-identity credential. Without it, every new Tailscale Service waits in the admin console. Commercial platforms have split into two camps. Signadot and Okteto Divert share a baseline and route each request by header. Bunnyshell, Release and Shipyard copy the whole app per PR. Request routing works only if every service propagates a header in application code. That rules it out for a tool that wants 80% isolation with no code changes. Sandbox-to-main calls by fully qualified service name (FQDN), with no routing back into the sandbox, are the right v1 trade-off. The real hazards sit elsewhere. Async consumers steal main's messages. Hook migrations run against borrowed databases. Charts install cluster-scoped objects that collide across sandboxes. Let's Encrypt's 50-certificates-per-week limit applies to the whole tailnet. Anything outside the namespace becomes an orphan when teardown fails. Copy the UX from Tilt's two-status resource table and k9s's key vocabulary. Build on Helm 4 and Bubble Tea v2, because Helm 3 left security support in November 2026.

## One IT change request removes per-sandbox Tailscale approvals

The Tailscale Kubernetes operator exposes services in two modes, and they scale very differently. In **standalone mode** each Ingress or Service gets its own proxy Pod, and "the Operator provisions a new Tailscale node in your tailnet" ([Tailscale quickstart](https://tailscale.com/docs/kubernetes-operator/quickstart)). In **HA mode** a fixed ProxyGroup of proxy replicas (default 2) fronts many Ingresses. The operator creates a Tailscale Service for each one: a virtual IP plus a MagicDNS name, not a new device ([ProxyGroup concepts](https://tailscale.com/docs/kubernetes-operator/concepts/proxygroup.md); [Cluster ingress](https://tailscale.com/kb/1439/kubernetes-operator-cluster-ingress)). With a ProxyGroup, sandbox count does not change device count. That matters for billing: plans include **50 tagged resources, and each one beyond that costs $1/month** ([Tailscale pricing](https://tailscale.com/pricing)). Five standalone proxies per sandbox across 20 sandboxes would exceed the allowance. One ProxyGroup would not.

On the approval question, the operator mints its proxy auth keys with `Preauthorized = true`, so device approval never blocks its proxies ([operator source, sts.go](https://github.com/tailscale/tailscale/blob/main/cmd/k8s-operator/sts.go)). Tailscale Services work differently. By default, "administrators must approve or deny new advertisements," unless an `autoApprovers` entry maps the service name or tag to allowed host tags ([Tailscale Services](https://tailscale.com/kb/1552/tailscale-services)). The one-time setup is therefore:

- Enable HTTPS and MagicDNS.
- Add `tagOwners` entries for `tag:k8s-operator` and `tag:k8s`.
- Add `autoApprovers.services`.
- Add a grant so reviewers can reach the services.
- Create an OAuth client with Devices Core, Auth Keys and Services write scopes ([quickstart](https://tailscale.com/docs/kubernetes-operator/quickstart)).

Only Owners, Admins, Network admins and IT admins can create that client ([OAuth clients](https://tailscale.com/docs/features/oauth-clients)). After that, new hostnames, new Ingresses, deletions and pre-authorized EC2 boxes need no human. There are two ways the answer becomes "yes, IT approves each one":

- `autoApprovers.services` is missing.
- EC2 boxes join without `preauthorized=true` on a tailnet with device approval on. A box "awaiting approval cannot send or receive traffic" ([Device approval](https://tailscale.com/docs/features/access-control/device-management/device-approval)).

For EC2 boxes, workload identity federation can replace a baked-in secret. It needs IAM outbound identity federation enabled once per AWS account ([Tailscale WIF, AWS](https://tailscale.com/docs/features/workload-identity-federation?tab=aws)).

Certificates impose a harder constraint than approvals. ts.net is on the Public Suffix List, so each tailnet counts as its own domain for Let's Encrypt. Tailscale documents a limit of **50 new certificates per week across the whole tailnet**, plus 5 duplicates per week, and says "nothing exempts initial issuance" ([Tailscale: LE rate limits](https://tailscale.com/docs/kubernetes-operator/manage-and-configure/lets-encrypt-rate-limits.md)). A fresh `pr-1234-orders` hostname for every PR uses up that budget, and other teams' `tailscale cert` and Serve use draws from the same pool. The HA path also holds back port 443 until the cert is issued, so the first request to a new name waits ([ingress-for-pg.go](https://github.com/tailscale/tailscale/blob/main/cmd/k8s-operator/ingress-for-pg.go)). The source code adds two more constraints:

- The Tailscale Service name is `svc:<hostname>` and is global across the tailnet, so two clusters cannot claim the same name.
- Only `tls.hosts[0]` is read, so each Ingress gets exactly one hostname.

Mitigations:

- Enable the shared ACME account (`sharedACMEAccountKey`) so renewals are exempt.
- Reuse stable slot hostnames.
- Issue a real certificate only for sandboxes marked for review. WireGuard already encrypts plain HTTP inside the tailnet.
- Ask Let's Encrypt for a limit increase for the tailnet if needed ([LE community thread](https://community.letsencrypt.org/t/rate-limit-adjustment-was-approved-by-lets-encrypt-but-the-default-50-cert-limit-is-still-being-enforced-on-our-domain/248402)).

For cluster access, a `kube-apiserver` ProxyGroup in `auth` mode impersonates the caller's tailnet identity. A namespace-scoped RoleBinding created alongside each sandbox then gives the developer kubectl access without AWS IAM ([API server over Tailscale](https://tailscale.com/docs/kubernetes-operator/api-server-access/setup-api-over-tailscale.md)).

The EC2+k3s backend is simple, but it needs layered cleanup guarantees:

- k3s runs on arm64 with 2 cores and 2 GB ([k3s requirements](https://raw.githubusercontent.com/k3s-io/docs/main/docs/installation/requirements.md)).
- `--tls-san` adds the tailnet name to the API cert ([k3s server CLI](https://raw.githubusercontent.com/k3s-io/docs/main/docs/cli/server.md)).
- An OS shutdown only *stops* an EBS-backed instance unless `InstanceInitiatedShutdownBehavior=terminate` is set, and that setting is ignored for API `StopInstances` ([AWS docs](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/Using_ChangingInstanceInitiatedShutdownBehavior.html)).
- Containers on the box need IMDSv2 hop limit 2 ([AWS IMDS](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/configuring-IMDS-new-instances.html)).
- Tailscale removes ephemeral nodes 30–60 minutes after their last activity ([Ephemeral nodes](https://tailscale.com/docs/features/ephemeral-nodes)).

The cleanup stack is therefore an in-guest `shutdown -h +TTL` with terminate-on-shutdown, an `expires-at` tag swept by a scheduled Lambda, and an ephemeral tailnet node. A t4g.large costs **$0.0672/h** on demand, about $12/month at 8 hours a day ([instances.vantage.sh](https://instances.vantage.sh/aws/ec2/t4g.medium)). No published benchmark gives k3s-on-EC2 cold-start time, so measure it.

## Namespaces win until a chart ships cluster-scoped objects

vcluster is the obvious candidate for "isolated" mode, but it is overkill as the default. Practitioners report startup under 20 seconds and about 180–200 MB idle per control plane. These are anecdotes, not benchmarks ([DEV](https://dev.to/controlplanelab/stop-using-shared-staging-how-to-spin-up-ephemeral-kubernetes-environments-in-20-seconds-with-387d); [Cloudatler](https://cloudatler.com/blog/ephemeral-environments-cost-management-a-technical-finops-guide)). Licensing narrows the open-source value:

- **Custom-resource syncing and sync patches** need the Free tier, which requires a Platform connection ([vcluster OSS vs Free](https://vcluster.com/docs/vcluster/introduction/oss-vs-free)).
- **Auto sleep** is Enterprise.
- **Auto-delete** is Platform-only ([vcluster sleep](https://vcluster.com/docs/vcluster/key-features/sleep)).

The EKS target adds risk. Issue #3578 reports vcluster failing to sync objects on EKS 1.34/1.35 hosts in 2026 ([loft-sh/vcluster#3578](https://github.com/loft-sh/vcluster/issues/3578)). vcluster does have one good idea for k8scmdr: `networking.replicateServices.fromHost` maps a host Service into the virtual cluster under its expected name. That mirrors the per-dependency "shared" toggle ([replicate services](https://vcluster.com/docs/vcluster/vcluster-yaml/networking/replicate-services)). vcluster earns its cost only when a chart renders CRDs, ClusterRoles, webhooks or operators. On the k3s backend the whole cluster already belongs to the sandbox, so it adds nothing there.

Namespace-per-sandbox has a well-documented set of failures. Cluster-scoped objects collide, and "the second one to sync wins." A SealedSecret sealed for one namespace will not decrypt in the next one; the sync shows green while the pod crash-loops ([Amoniac 2026](https://amoniac.eu/blog/post/preview-environments-in-2026-beyond-a-namespace-per-pull-request)). Namespaces get stuck in Terminating on finalizers. Force-stripping those finalizers orphans external infrastructure, and the guidance is never to treat "no matching namespace" as permission to delete a cloud resource ([OneUptime 2026-11](https://oneuptime.com/blog/post/2026-11-20-cleanup-preview-environments-ttl-owner-extensions-orphan-sweeps/view)). One open-source controller avoids a deletion deadlock by keeping preview records in a separate control namespace, never inside the namespace being deleted ([preview-environment-controller](https://github.com/dsouzae/preview-environment-controller)). The fix for collisions is mechanical: run `helm template` before install and flag any cluster-scoped kind. That check decides correctness for isolated mode, and it is the trigger to escalate to vcluster or k3s.

The environment-file conventions have settled on a common shape. Okteto's manifest has `build`, `dependencies` (with `depends_on`, `wait` and `timeout`), `deploy`, `destroy` hooks for out-of-namespace resources, and `external` links shown in the UI ([Okteto manifest](https://www.okteto.com/docs/reference/okteto-manifest/)). Its garbage collector sleeps a namespace after 3 hours idle and deletes it 14 days later. A `dev.okteto.com/persistent` label opts a namespace out, which is the lifecycle model to copy ([Okteto cleanup](https://www.okteto.com/docs/admin/cleanup)). Garden ties automatic cleanup to a paid cloud agent ([Garden AEC](https://docs.garden.io/using-garden-with/kubernetes/automatic-environment-cleanup)). That is a reminder that TTL enforcement has to live in something that runs when the laptop is closed.

## Outbound-only borrowing gives shared mode without propagation headers

Every production system that routes requests between a shared baseline and per-developer forks depends on context propagation:

- **Lyft's staging overrides** carried override metadata as OpenTracing baggage through a modified Envoy filter ([InfoQ](https://www.infoq.com/news/2022/03/scaling-testing-acceptance-lyft/)).
- **Uber's SLATE** routes on a tenancy header at the edge and defaults to a 2-day TTL ([Uber](https://www.uber.com/blog/simplifying-developer-testing-through-slate)).
- **Signadot** routes at the destination pod on an OTel `baggage` key.

Signadot states the constraint plainly: "a service mesh cannot propagate context automatically," so the key has to be forwarded in application code on every hop ([Signadot: Sandbox concept](https://signadot.com/docs/concepts/sandbox)). Signadot is cheap enough to buy later. The Business tier is **$250/month for 100 sandboxes** and the free tier allows 50 per month ([Signadot pricing](https://www.signadot.com/pricing)). But the adoption cost is instrumenting every service, not the licence.

So shared mode in v1 should be one-directional. Sandboxed services call unchanged services at `svc.main-ns.svc.cluster.local`, injected through Helm values, or through ExternalName aliases when a chart hard-codes short names. Main never calls back into the sandbox. When the changed service sits in the middle of a call chain, deploy its upstream callers into the sandbox as well instead of routing requests. This design is reasoned rather than proven: the research found no first-hand reports of teams running it in production. Several adjacent rules follow from it:

- If main namespaces use default-deny NetworkPolicies, they need an allow rule for sandbox namespaces.
- IRSA trust policies are scoped to `namespace:serviceaccount`, so new namespaces need wildcard trust or per-sandbox associations.
- ExternalName is a DNS CNAME, so Host headers and TLS SNI keep the short name. Check this against the Kubernetes docs before relying on it.

Async infrastructure breaks borrowing most often. A sandbox consumer that joins the shared consumer group does "precisely what sandboxed variants must not do": it takes a share of main's messages ([Signadot: event-driven testing](https://www.signadot.com/blog/testing-event-driven-architectures-with-signadot)). mirrord's docs describe the default behaviour the same way: a local consumer competes with the deployed app and with teammates ([mirrord queue splitting](https://metalbear.com/mirrord/docs/using-mirrord/queue-splitting)). Safe defaults without headers:

| Resource | Default |
|---|---|
| Kafka | Rewrite the consumer group per sandbox, and watch `auto.offset.reset=earliest` replaying the whole topic |
| SQS | Sandbox-private queues; SQS has no consumer groups, so any poller on the shared queue steals |
| CronJobs | Suspended when data is borrowed |
| Leader-election and lock names | Suffixed per sandbox |
| Webhooks | Documented as reaching main only |

For "run one service locally," mirrord is the better complement. It is MIT-licensed, needs no root daemon, and the free tier is fine when the target is the developer's own sandbox deployment in `steal` mode. In mirror mode outgoing writes happen twice ([mirrord traffic](https://metalbear.com/mirrord/docs/reference/traffic)), and its agent runs privileged, which Pod Security Admission `baseline` blocks ([mirrord security](https://metalbear.co/docs/managing-mirrord/security)). Telepresence is still Apache-2.0 and releasing, but by a competitor's account it lost its commercial backer and has effectively one maintainer ([Signadot comparison](https://www.signadot.com/blog/the-ultimate-guide-to-telepresence-alternatives-in-2025)).

## Push over the tailnet, pull from localhost on the node

The registry design rests on one fact: **containerd on the node, not the pod, pulls the image**, so cluster DNS names do not resolve for pulls. The standard recipe from kind, Tilt and ctlptl is a `hosts.toml` under `/etc/containerd/certs.d/` that redirects a registry name to an endpoint the node can reach ([kind local registry](https://kind.sigs.k8s.io/docs/user/local-registry/); [containerd hosts](https://containerd.io/docs/2.1/hosts/)). On AL2023 EKS nodes, nodeadm's `spec.containerd.config` merges inline TOML. `config_path` "is not set by default" and has to be added in launch-template user data ([spegel getting started](https://spegel.dev/docs/getting-started/); [nodeadm API](https://awslabs.github.io/amazon-eks-ami/nodeadm/doc/api/)). Bottlerocket's containerd config "can't be changed after the AMI is deployed," and a maintainer has said it does not support insecure registries ([bottlerocket #1922](https://github.com/bottlerocket-os/bottlerocket/discussions/1922)). Check which AMI the shared cluster runs before committing.

The cleanest design gives one image one name. The laptop pushes to the registry's tailnet hostname, which has a real TLS cert. Each node's `hosts.toml` for that same hostname points at `http://localhost:<NodePort>`. Pod specs then use the exact name that was pushed, and nodes never need tailnet DNS. Whether kube-proxy on AL2023 answers a NodePort on 127.0.0.1 is unverified. A hostPort DaemonSet avoids the question. On k3s, `/etc/rancher/k3s/registries.yaml` generates the same config. It must be written before k3s starts and needs an explicit `http://` scheme for plain HTTP ([k3s private registry](https://docs.k3s.io/installation/private-registry)).

For the registry itself:

- **Zot.** A single binary with built-in GC, dedupe and retention, and it supports Arm ([zot docs](https://zotregistry.dev/v2.1.24/)). It fits a churn-heavy store better than distribution, whose garbage collection is offline-oriented ([OneUptime GC guide](https://oneuptime.com/blog/post/2026-11-20-distribution-registry-safe-garbage-collection/view)).
- **Spegel and the k3s embedded mirror.** Pull-through P2P caches only. The k3s mirror "cannot be pushed to with docker push" ([k3s embedded mirror](https://docs.k3s.io/installation/registry-mirror)).
- **Kaniko.** Google archived it in June 2025, and it survives as maintenance-only forks ([Chainguard](https://www.chainguard.dev/unchained/fork-yeah-were-bringing-kaniko-back)). Don't build on it.

Macs build linux/arm64 natively, avoiding QEMU, which Docker calls "much slower" ([Docker Kubernetes driver](https://docs.docker.com/build/builders/drivers/kubernetes/)). Local build plus an incremental layer push should be the default. ko is the obvious choice for Go services. A buildx Kubernetes builder with an arm64 nodeSelector and a PVC cache is the opt-in for large builds or PR bots. Per-sandbox repo prefixes (`<registry>/<sandbox-id>/<svc>`) make teardown a manifest delete followed by registry GC.

## Template clones beat snapshots for the clone data mode

Postgres `CREATE DATABASE … TEMPLATE` is the cheapest clone mode, with one hard rule: "no other sessions can be connected to the template database while it is being copied" ([PostgreSQL: CREATE DATABASE](https://www.postgresql.org/docs/current/sql-createdatabase.html)). Golden databases must therefore be dedicated, connection-locked templates, refreshed by building a new version and switching to it, never by editing the live template. The two strategies trade off differently:

- **`WAL_LOG`** is the default and suits small templates.
- **`FILE_COPY`** writes far less WAL, but "forces the system to perform a checkpoint both before and after," which affects every other sandbox on the instance.

One vendor benchmark showed a 30 GB clone taking 18 s with WAL_LOG and about 200 ms with FILE_COPY on a copy-on-write filesystem ([Pigsty](https://doc.pigsty.io/docs/pgsql/backup/database)). Plain EBS has no reflink, so expect copy time to scale with size there.

EBS snapshot restore is the wrong default for databases. New volumes lazy-load from S3, with **70–90 ms reads** until initialized, and one AWS example took about 7 hours to pre-warm ([AWS Storage Blog](https://aws.amazon.com/blogs/storage/addressing-i-o-latency-when-restoring-amazon-ebs-volumes-from-ebs-snapshots)). The EBS CSI `volumeInitializationRate` parameter (100–300 MiB/s) is the practical fix ([aws-ebs-csi-driver parameters](https://github.com/kubernetes-sigs/aws-ebs-csi-driver/blob/master/docs/parameters.md); [AWS What's New](https://aws.amazon.com/about-aws/whats-new/2025/05/ebs-provisioned-rate-volume-initialization)). Restored volumes still pin pods to one AZ. CloudNativePG covers all three modes in one shape and ships arm64 images ([CNPG recovery](https://cloudnative-pg.io/docs/1.28/recovery); [postgres-containers](https://github.com/cloudnative-pg/postgres-containers)):

| Mode | CloudNativePG mechanism |
|---|---|
| Seed | `initdb` plus a migration Job |
| Clone | `recovery.volumeSnapshots`, or TEMPLATE on a shared instance |
| Shared read-only | A managed read-only role |

CloudNativePG retains its VolumeSnapshots after the Cluster is deleted, which makes them a guaranteed orphan source ([CNPG appendix](https://cloudnative-pg.io/docs/devel/appendixes/backup_volumesnapshot)). Self-hosted Neon-style branching (Peat, Vela) is still alpha or beta ([Peat](https://raw.githubusercontent.com/Zabaca/peat/main/README.md)).

Two emulators that teams used to reach for changed in the last year. **LocalStack Community was archived on 2026-03-23 and now requires an auth token** ([LocalStack blog](https://blog.localstack.cloud/the-road-ahead-for-localstack/)). **MinIO CE went into source-only maintenance mode** ([InfoQ](https://www.infoq.com/news/2025/12/minio-s3-api-alternatives)). Plan instead on real SQS and S3 resources with a per-sandbox prefix and tags, or on SeaweedFS or Garage.

Helm hooks make a weak base for seeding:

- They block the client.
- A failed hook fails the whole release.
- "Hook resources are not tracked or managed as part of the release" ([Helm hooks](https://helm.sh/docs/topics/charts_hooks)).
- `pre-install` hooks run before the chart's ConfigMaps exist ([helm#8694](https://github.com/helm/helm/issues/8694)).

Shared-read-only mode also has to enforce read-only credentials and strip migration hooks. Otherwise one sandbox's `pre-install` migration rewrites main's schema.

## Reapers, two-status rows and Helm 4 shape the tool itself

Off-the-shelf TTL controllers are weak:

- **kube-janitor** has had no release since July 2023 ([Codeberg](https://codeberg.org/hjacobs/kube-janitor)).
- **Kyverno's classic CleanupPolicy** is deprecated in 1.18 in favour of CEL DeletingPolicy. Its `cleanup.kyverno.io/ttl` label still works on any resource ([Kyverno 1.18](https://release-1-18-0.kyverno.io/docs/policy-types/cleanup-policy/)).

Namespace deletion does not touch Kafka topics, SQS queues, retained EBS volumes or CNPG snapshots. On EKS, an Ingress with the AWS LB Controller finalizer commonly strands a namespace in Terminating ([DEV: stuck namespace on EKS](https://dev.to/jajera/fixing-a-stuck-terminating-namespace-on-eks-2adm)). AWS advises deleting load-balancer Services and Ingresses first so their cloud resources go away cleanly ([AWS re:Post](https://repost.aws/knowledge-center/eks-delete-cluster-resources)). k8scmdr therefore needs its own reaper. It should run an ordered teardown, sweep external resources by tag, and report blocking finalizers without stripping them.

On the UX side, Tilt sets the bar. Each resource row shows **update status** (build and apply) separately from **runtime status** (pods ready), alongside a manual-trigger button and logs filterable by source, level and regex. Docker build failures and Kubernetes events surface as visible errors ([Tilt UI](https://docs.tilt.dev/tutorial/3-tilt-ui.html)). That maps directly onto k8scmdr's explicit deploy. k9s sets the key vocabulary users expect:

| Key | k9s action |
|---|---|
| `:` | Command mode |
| `/` | Filter, with `!`, `-l` and `-f` modifiers |
| `?` | Help |
| `esc` | Back |
| `ctrl-d` | Delete with confirmation |

k9s also keeps per-context config with `readOnly` and skins ([k9s README](https://cdn.jsdelivr.net/gh/derailed/k9s@master/README.md)).

The engine choices are dated:

- **Helm 4** went GA in November 2025. **Helm 3 security fixes ended November 11, 2026** ([Helm blog](https://helm.sh/blog/helm-4-released)), so embed `helm.sh/helm/v4`. Its README still says the Go SDK "is changing" ([pkg.go.dev](https://pkg.go.dev/helm.sh/helm/v4)), so wrap it behind a narrow interface. An open PR describes goroutine leaks when a context is cancelled mid-wait ([helm#13135](https://github.com/helm/helm/pull/13135)).
- **Bubble Tea v2** went stable on **23 Feb 2026** with `charm.land` import paths and `View() tea.View`, so most v1 snippets will not compile ([Charm blog](https://charm.land/blog/v2/); [upgrade guide](https://github.com/charmbracelet/bubbletea/blob/main/UPGRADE_GUIDE_V2.md)). Panics inside Cmds are not recovered and leave the terminal in raw mode. Messages from goroutines arrive in no guaranteed order ([leg100](https://leg100.github.io/en/posts/building-bubbletea-programs/)).
- **Port-forwarding** should use client-go's WebSocket dialer with SPDY fallback, which kubectl has defaulted to since 1.31 ([Kubernetes blog](https://kubernetes.io/blog/2024/08/20/websockets-transition)).

For the config file, Kubebuilder markers and CEL `XValidation` let one set of Go types produce both the future CRD schema and a JSON Schema for editors ([Kubebuilder markers](https://book.kubebuilder.io/reference/markers/crd-validation)). Skaffold's long `v4betaN` tail and its `skaffold fix` upgrader show the cost of schema churn ([Skaffold deprecation](https://skaffold.dev/docs/references/deprecation/)). DevSpace's shell pipelines and Tilt's Starlark reload problems show the cost of logic in config ([DevSpace reference](https://www.devspace.sh/docs/configuration/reference); [tilt#6349](https://github.com/tilt-dev/tilt/issues/6349)).

## Conclusion

The research moves k8scmdr's hardest problems away from where they looked at the start. Isolation mechanics, meaning namespace versus vcluster versus k3s, are mostly solved: namespaces plus a pre-install check for cluster-scoped objects cover the 80% case. The real design work is at the edges the namespace does not contain:

- Tailnet-wide certificate and service-name budgets.
- Shared async consumers.
- Write paths into borrowed databases.
- Every cloud resource that outlives `kubectl delete ns`.

The "shared" toggle is safe only if it means "outbound reads to main, private everything that consumes or mutates." The tool's credibility depends less on deploy speed than on a reaper that works when the laptop is closed. A paid product (Signadot at $250/month) is a realistic buy-versus-build exit if mid-chain request routing becomes the dominant need.

## Design recommendations for v1

1. **Tailscale:** file one IT change request covering HTTPS and MagicDNS; `tagOwners` for `tag:k8s-operator`, `tag:k8s` and `tag:k8scmdr-sandbox`; an `autoApprovers.services` entry scoped to a k8scmdr tag or `svc:` prefix; reviewer grants; one OAuth client for the operator; and an EC2 bootstrap path (an OAuth client or AWS WIF). After that, no per-sandbox approvals are needed.
2. **Ingress:** use one ingress ProxyGroup per cluster, with each sandbox ingress as a ProxyGroup-backed Ingress (one hostname each). Never use standalone proxies per service. Include cluster and env in hostnames, because `svc:<hostname>` is global across the tailnet.
3. **Certificates:** enable `sharedACMEAccountKey`. Mint pretty TLS hostnames only for sandboxes marked "for review" and use tailnet HTTP otherwise. Track weekly issuance against the 50/week tailnet budget in the TUI.
4. **Cluster access:** use one `kube-apiserver` ProxyGroup in `auth` mode on EKS, and have k8scmdr create a namespace RoleBinding for the owner. On k3s, use host tailscaled with `--tls-san <box>.<tailnet>.ts.net`.
5. **EC2+k3s:** join as ephemeral + preauthorized + tagged, set `InstanceInitiatedShutdownBehavior=terminate`, run in-guest `shutdown -h +TTL`, set an `expires-at` tag swept by a Lambda, use IMDSv2 hop limit 2, disable Traefik and ServiceLB when Tailscale handles exposure, and write `registries.yaml` before k3s starts. Sleep means stop the instance.
6. **Isolation:** default to namespace-per-sandbox with ResourceQuota, LimitRange and labels (`k8scmdr/owner`, `/sandbox`, `/expires-at`). Run `helm template` before install and block or escalate on CRDs, ClusterRoles, webhooks, StorageClasses and hard-coded namespaces. Defer vcluster to an opt-in `isolation: vcluster` with a pinned version and distro.
7. **Shared mode:** shared means outbound only. Inject `svc.main-ns.svc.cluster.local` through Helm values, with ExternalName as a fallback. Deploy upstream callers into the sandbox rather than routing requests. Add a NetworkPolicy allow from sandbox namespaces into main and deny main into sandboxes.
8. **Async safe defaults** (per-sandbox toggles): rewrite Kafka consumer groups, create private SQS queues, suspend CronJobs, suffix lock and Lease names, and document webhooks as main-only.
9. **Data modes:**
   - Seed: an explicit k8scmdr-run Job, not Helm hooks.
   - Clone: Postgres TEMPLATE from a connection-locked golden database, with creates rate-limited per instance. Use `volumeInitializationRate` if snapshot-based.
   - Shared read-only: enforced by read-only credentials, with migration hooks stripped.
   - Redis: per-sandbox pod.
   - S3 and SQS: real resources with a prefix and tag. Do not use LocalStack or MinIO.
10. **Registry and builds:** run Zot per cluster or k3s host. The laptop pushes to the tailnet name, and nodes redirect that name to `localhost` through `hosts.toml` (nodeadm on AL2023). Use per-sandbox repo prefixes and immutable git-SHA tags. Default to local arm64 build (ko for Go), with an opt-in buildx Kubernetes builder. Do not use kaniko.
11. **Reaper:** a Go CronJob or controller reusing k8scmdr libraries, with records kept in `k8scmdr-system`, not in the sandbox namespace. Tear down in this order:
    1. LB Services and Ingresses.
    2. CNPG clusters and their snapshots.
    3. `helm uninstall` and leftover hook Jobs.
    4. The namespace.
    5. A tag sweep of EBS volumes, snapshots, SQS queues, Kafka topics, S3 prefixes and registry repos.

    Alert on namespaces stuck in Terminating, and never strip finalizers. Copy Okteto's lifecycle: sleep after N hours idle (scale to 0, keep PVCs), delete N days later, with a `persistent` label as the opt-out.
12. **Engine:** embed Helm v4 (pinned 4.3.x) behind a narrow interface, with one `action.Configuration` per operation, an explicit `ConfigFlags` context, bounded parallel installs, an explicit timeout and rollback-on-failure. Route Helm's slog and klog away from stdout.
13. **TUI:** Bubble Tea v2 with:
    - A Tilt-style two-status table (DEPLOY and RUNTIME).
    - k9s keys (`:` `/` `?` `esc`).
    - Typed-name confirmation for destroy.
    - Kubernetes events shown as error lines.
    - Ring-buffered logs batched at 10–20 Hz.
    - Operation IDs on every async message.
    - `recover()` in every Cmd.
    - The active context and AWS account always visible.
    - Unit tests that call `Update` directly, plus a few teatest golden tests.
14. **Config:** use `apiVersion: k8scmdr.<company>.io/v1alpha1`, `kind: Sandbox`, with Go types and Kubebuilder markers as the single source for the CRD and JSON Schema. Keep the spec declarative with no scripts. Copy Okteto's `dependencies` fields (`depends_on`, `wait`, `timeout`) plus `mode: shared|isolated`, `destroy`, `external[]` and `ttl`. Keep CLI preferences in a separate user config. Ship `k8scmdr convert` before `v1alpha2`.

## Open risks and unverified items

- **Tailscale:** no documented limit on Tailscale Services per ProxyGroup or tailnet; whether Services are ever billed; whether `ephemeral` and `preauthorized` apply on the WIF `--audience` path; and whether IT will accept a broad `svc:*` auto-approver rather than a scoped one.
- **Let's Encrypt:** other teams' certificate use on the same tailnet competes for the 50/week budget. A limit increase has needed a redeploy on LE's side in at least one case.
- **EKS node config:** which AMI the shared cluster's nodes run (AL2023 vs Bottlerocket, and managed vs Auto Mode or Karpenter). This decides whether `hosts.toml` can be set at all. Whether kube-proxy answers a NodePort on 127.0.0.1 is also unverified.
- **arm64 images:** support is unverified for vcluster, mirrord's agent, Signadot's operator, SeaweedFS, Garage and LocalEmu.
- **Startup times:** k3s-on-EC2 cold start and vcluster startup have no benchmarks, only anecdotes. Measure both before promising them in the UX.
- **Shared mode:** "outbound-only FQDN borrowing" is reasoned, not evidenced in production. ExternalName caveats (Host header, SNI, NetworkPolicy) were not re-verified against the Kubernetes docs.
- **IRSA and Pod Identity:** trust policy changes needed for dynamic sandbox namespaces in the shared cluster are unscoped.
- **Postgres:** `file_copy_method=clone` (believed PG18+) is unverified. There is no TEMPLATE-clone benchmark on EBS gp3 and no current FSR pricing.
- **Helm v4:** exact SDK field names (wait strategy, rollback-on-failure, server-side apply), whether the cancel-during-wait goroutine leak (PR #13135) is fixed, and whether `action.Configuration` is thread-safe.
- **Bubble Tea v2:** the recommended panic-handling pattern and the replacement for `tea.LogToFile` are unconfirmed.
- **Vendor-sourced claims:** Telepresence maintainer and sponsor status comes only from a competitor's blog. Several 2026 preview-environment blogs are vendor content and may be AI-assisted, so treat their numbers as indicative.
- **Builds over Tailscale:** push throughput over DERP-relayed vs direct WireGuard paths was not measured. It decides whether local build plus push stays the right default for remote developers.
