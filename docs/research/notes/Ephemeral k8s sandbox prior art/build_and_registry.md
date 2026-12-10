# In-cluster image building and on-demand registries for k8scmdr sandboxes (EKS arm64 + k3s), as of Dec 2026

Research note scope: 15 tool calls; primary docs fetched for k3s, spegel, buildx kubernetes driver, nodeadm API. Several items (Bottlerocket mirror details, Zot feature specifics, ko, Tailscale cert specifics) could not be confirmed from fetched pages and are flagged in Inferences / Gaps as background knowledge, not verified.

## Q1. How do EKS nodes pull from an in-cluster registry (containerd on the node, not the pod, does the pull)?

### Takeaway
Configure containerd on each node with a `hosts.toml` mirror (`config_path = "/etc/containerd/certs.d"`). On AL2023 you do this with nodeadm `spec.containerd.config` in launch-template user data. Point the mirror at something the node itself can reach, such as `localhost:<NodePort>`, a hostPort DaemonSet, or a node-reachable IP or name. Cluster DNS `*.svc.cluster.local` will not work. Bottlerocket is more locked down: its containerd config cannot be edited after boot, and its mirror settings appear to be HTTPS-only.

### Cited Findings
- The `localhost` trick is the standard kind/Tilt/ctlptl recipe. Enable containerd's registry config dir and write `/etc/containerd/certs.d/localhost:<port>/hosts.toml` on each node to redirect `localhost:<port>` to the real registry endpoint. Inside a node, `localhost` is namespace-local, so the redirect is required. — [kind Local Registry docs](https://kind.sigs.k8s.io/docs/user/local-registry/); [kind-with-registry.sh](https://kind.sigs.k8s.io/examples/kind-with-registry.sh); [ironcore-dev PR #310](https://github.com/ironcore-dev/network-operator/pull/310)
- Tilt discovers a local registry through the `local-registry-hosting` ConfigMap in `kube-public` (KEP-1755 convention). Otherwise it falls back to the much slower `kind load`. ctlptl creates the cluster and registry together (`ctlptl create cluster kind --registry=ctlptl-registry`). — [Tilt: Choosing a Local Dev Cluster](https://docs.tilt.dev/choosing_clusters); [ctlptl wiki](https://github.com/tilt-dev/ctlptl/wiki)
- containerd hosts.toml layout: one directory per registry host containing `hosts.toml`, plus an optional `_default` directory as a catch-all. To use only the mirror and never the upstream, set the mirror as `server` rather than as a `[host]`. In containerd 2.x, `config_path` lives under the `io.containerd.cri.v1.images` registry plugin. In 1.x it lives under `io.containerd.grpc.v1.cri`. — [containerd 2.1 hosts docs](https://containerd.io/docs/2.1/hosts/); [Debian containerd 2.1.4 hosts.md](https://sources.debian.org/src/containerd/2.1.4~ds2-5/docs/hosts.md)
- nodeadm (AL2023) `NodeConfig.spec.containerd.config` is "an inline containerd configuration TOML that will be merged with the defaults". `spec.containerd.baseRuntimeSpec` also exists. The API page does not document `config_path` or `hosts.toml`. — [nodeadm API reference](https://awslabs.github.io/amazon-eks-ami/nodeadm/doc/api/)
- Spegel's EKS guide confirms the AL2023 path. Use nodeadm user data (`application/node.eks.aws`, `kind: NodeConfig`) with `spec.containerd.config` to set the registry `config_path` and `discard_unpacked_layers = false`. AL2023 discards unpacked layers by default, and `config_path` "is not set by default". — [spegel getting started](https://spegel.dev/docs/getting-started/)
- Bottlerocket's containerd config "can't be changed after the AMI is deployed". Spegel's workaround uses a bootstrap container to add a mirror entry and requires Bottlerocket v1.56 or later. — [spegel getting started](https://spegel.dev/docs/getting-started/)
- Bottlerocket `settings.container-registry.mirrors` examples use `https://` endpoints, and the runtime still falls back to the default registry if mirrors fail. In a GitHub discussion, a maintainer said Bottlerocket "doesn't support insecure registries" (date unclear, so possibly stale). — [Bottlerocket 1.14.x container-registry settings](https://bottlerocket.dev/en/os/1.14.x/api/settings/container-registry/); [bottlerocket discussion #1922](https://github.com/bottlerocket-os/bottlerocket/discussions/1922)
- Exposing a registry over a Tailscale Ingress works only if the nodes themselves are on the tailnet. "Without Tailscale on the nodes, containerd cannot reach the registry" (homelab note, not official). — [anton notes: tailscale extension](https://wcygan.github.io/anton/notes/tailscale-extension)

### Inferences
- **Simplest robust EKS pattern (inference):** run the registry as a Deployment with a fixed NodePort (for example 30500). Bake `/etc/containerd/certs.d/localhost:30500/hosts.toml` into the node group via nodeadm, or have a privileged DaemonSet drop it, then image refs become `localhost:30500/sandbox-x/app:tag`.
  - kube-proxy makes a NodePort answer on every node's own IP, but whether it answers on `127.0.0.1` depends on kube-proxy mode and `--nodeport-addresses`, so verify this. The common EKS VPC CNI with iptables kube-proxy has historically accepted localhost NodePort traffic (`route_localnet`), but this is not verified here.
  - A hostPort or hostNetwork registry DaemonSet avoids that kube-proxy ambiguity, but it costs one registry pod per node, or hostPort on a single node pinned by nodeSelector.
- **Insecure registry (inference, from containerd behaviour):** containerd treats `localhost` registries as HTTP-allowed. That is why kind and k3d use `localhost:<port>` and need no TLS. Any non-localhost name needs either a `hosts.toml` with `skip_verify` / `http://` server or real TLS.
- **Self-managed nodeadm vs managed node groups (inference):** with self-managed or custom launch-template node groups you own the user data, so nodeadm merges are easy. For EKS Auto Mode or Karpenter-managed Bottlerocket, node-level containerd edits are constrained.
- **Tailscale with real TLS (background knowledge, unverified here):** `*.ts.net` hostnames can get Let's Encrypt certificates via `tailscale cert` or the operator's Ingress. That fixes TLS for laptop pushes, but nodes cannot resolve or reach a `ts.net` name unless they run tailscaled or the subnet router plus MagicDNS is wired into node DNS.
- **Recommended split:** the laptop pushes over Tailscale to the registry's tailnet name, which has real TLS and needs no insecure flags on the Mac. Nodes pull from `localhost:NodePort` via hosts.toml, which avoids tailnet DNS on nodes. The catch: one image has two different names, so the push name and the pod spec name differ.
  - Workaround: in hosts.toml, map the tailnet registry hostname itself (for example `/etc/containerd/certs.d/reg.tailXXXX.ts.net/hosts.toml`) with `server`/`host` = `http://localhost:30500`.
  - Then pods reference the same name the laptop pushed to, and the node silently redirects. This is the cleanest design (inference, a standard hosts.toml capability per the containerd docs).

### Gaps
- No AWS doc found showing a full nodeadm example with `config_path` and hosts.toml. Spegel's guide is the best source.
- Current Bottlerocket (1.4x+) support for `http://` mirror endpoints or a `settings.container-registry` insecure option could not be confirmed. The fetched page was nav-only.
- Not verified: whether EKS kube-proxy (iptables/ipvs/nftables) on AL2023 answers NodePort on 127.0.0.1 by default.
- No blog was found from a team running an in-cluster push registry on EKS specifically.

## Q2. Registry choice: Zot vs distribution (registry:2/3) vs Harbor vs spegel

### Takeaway
Spegel is not a push registry, so it does not fit as the sandbox image store (it is only a pull-through P2P cache). For a lightweight push target, Zot or distribution v3 both fit; Zot has built-in GC/retention and dedupe, which matters for ephemeral images. Harbor is overkill for ephemeral sandboxes (a footprint judgment, not sourced).

### Cited Findings
- **Zot:**
  - Single binary with no extra dependencies.
  - Garbage collection and deduplication built in; retention policies documented.
  - Built-in authn/authz.
  - Full and Minimal builds.
  - CNCF Sandbox project.
  - Docs list Arm platforms, including Raspberry Pi.
  - Docs at v2.1.24 at time of fetch.
  - — [zot docs v2.1.24](https://zotregistry.dev/v2.1.24/)
- **distribution:**
  - v3.0.0 is "the first v3 stable release since v2.8.3", and v3.1.0 and v3.1.1 have since shipped.
  - `garbage-collect` is offline-oriented, and `--delete-untagged` is the flag for removing manifests no tag references.
  - — [newreleases: distribution v3.0.0](https://newreleases.io/project/github/distribution/distribution/release/v3.0.0); [distribution v3.0.0-alpha.1](https://www.github.com/distribution/distribution/releases/tag/v3.0.0-alpha.1)
- distribution GC caution: a Nov 2026 guide recommends a dry run, stopping writers during GC, and reviewing digest-pinned images before using `--delete-untagged`. Untagged images survive normal GC because digest references keep them alive. Single blog post, not official docs. — [OneUptime: safe GC (2026-11-20)](https://oneuptime.com/blog/post/2026-11-20-distribution-registry-safe-garbage-collection/view); [DigitalOcean registry cleanup](https://docs.digitalocean.com/products/container-registry/how-to/clean-up-container-registry)
- **Spegel:**
  - A "stateless cluster local OCI registry mirror" that serves images other nodes have already pulled.
  - Push is not documented.
  - containerd only.
  - Needs `config_path` set and `discard_unpacked_layers = false`, and exits if those are misconfigured.
  - The README says the API is evolving, there is no guaranteed support, and the focus is home labs and individual contributors.
  - — [spegel GitHub](https://github.com/spegel-org/spegel); [spegel getting started](https://spegel.dev/docs/getting-started/)
- Kaniko and other builders push to any OCI registry, so registry choice is independent of the builder. See Q4.

### Inferences
- **Recommendation:** use one Zot instance per cluster (or per k3s host) on a PVC or hostPath. Namespace images by sandbox (`<registry>/<sandbox-id>/<svc>`) and delete that repo on teardown; see Q6.
  - distribution v3 also fits, but its GC traditionally needs a read-only window. Zot's online GC/retention suits churn better. Zot's GC is background and online per its docs feature list, but the exact config keys (`gcDelay`, `retention.policies`) were not fetched.
- **Spegel:** worth adding orthogonally on EKS to speed pulls of shared base images across nodes, but not as the sandbox image store.
- **Auth:** with Tailscale ACLs gating who reaches the registry, running Zot without auth (or with htpasswd for push only) is plausible for an internal tool. Anything reachable from inside the cluster can also pull, which is acceptable for dev.

### Gaps
- No fetched source gave memory/CPU footprint numbers for Zot vs distribution vs Harbor.
- Zot's exact retention policy config and S3 backend specifics were not fetched. Background knowledge says it supports S3 and local storage, unverified here.
- Harbor 2.x footprint (many components: core, jobservice, registry, DB, redis) is background knowledge, not cited.

## Q3. k3s: registries.yaml and the embedded registry mirror (spegel)

### Takeaway
On k3s, `/etc/rancher/k3s/registries.yaml` generates the containerd hosts config, which makes the single-EC2 path trivial: a mirror entry pointing at `http://localhost:<port>` or the node IP. The embedded spegel mirror (`--embedded-registry`) is read-only, so it is not a push target.

### Cited Findings
- **registries.yaml basics:**
  - It is read at startup to generate the containerd config. Restart k3s on each node after any change.
  - It is needed on every node that pulls, servers included if they run workloads.
  - — [k3s private registry docs](https://docs.k3s.io/installation/private-registry)
- **Mirror endpoints:**
  - containerd tries the mirror endpoints, then an implicit default endpoint last, which has no rewrites applied.
  - `--disable-default-registry-endpoint` removes that fallback for configured registries.
  - — [k3s private registry docs](https://docs.k3s.io/installation/private-registry)
- **HTTP and TLS:**
  - Plain HTTP needs an `http://` scheme on the endpoint; otherwise HTTPS is assumed.
  - `configs.<reg>.tls.insecure_skip_verify` skips verification.
  - — [k3s private registry docs](https://docs.k3s.io/installation/private-registry)
- **Gotchas:**
  - The `"*"` wildcard must be quoted.
  - Only `tls` (not `auth`) is inherited from the wildcard.
  - Kubelet errors may show only the default endpoint's error; the real log is `/var/lib/rancher/k3s/agent/containerd/containerd.log`.
  - `crictl` shows original image names even when they were pulled from a mirror.
  - Rewrites require the endpoint to differ textually from the default (for example by adding `:443`).
  - — [k3s private registry docs](https://docs.k3s.io/installation/private-registry)
- **Embedded registry mirror:**
  - Enabled with `--embedded-registry` on servers.
  - Each mirrored registry needs a `mirrors` entry (it can be empty, or `"*"`).
  - It serves on port 6443 and uses P2P on 5001.
  - The `latest` tag is not shared by default.
  - Trust model: all nodes are equally privileged. Anyone who can load images into one node's containerd can poison tags for others, and digests avoid this.
  - Not pushable: it "cannot be pushed to with docker push". Images can be injected via `ctr -n k8s.io image import`.
  - — [k3s embedded registry mirror docs](https://docs.k3s.io/installation/registry-mirror)
- RKE2 and k3s both embed spegel; spegel says to follow their docs instead of its own guide. — [spegel getting started](https://spegel.dev/docs/getting-started/)

### Inferences
- For the single-node k3s-on-EC2 path, two options:
  - **Option A (simplest):** no registry. Laptop builds, then `docker save | ssh/tailscale ... k3s ctr -n k8s.io images import -`. No registry, no TLS, no GC beyond `crictl rmi`. Slow for large images (no layer dedupe on transfer).
  - **Option B (better):** run Zot on the k3s host (hostPort or NodePort). Use a `registries.yaml` mirror entry for the tailnet name, pointing at `http://127.0.0.1:<port>`, plus `tailscale serve`/cert on the host for laptop pushes with real TLS. Layer-level incremental pushes make repeat deploys fast.
- k3s needs `registries.yaml` written before k3s first starts; edits need a restart. k8scmdr should write it in the EC2 user data before the k3s install.

### Gaps
- The version in which the k3s embedded registry went GA was not stated on the fetched page.

## Q4. Building: BuildKit in-cluster, kaniko status, ko, remote builders

### Takeaway
Kaniko is archived upstream (June 2025) and survives only as forks (Chainguard EmeritOSS, community forks), so don't build new tooling on it. For in-cluster builds, `docker buildx create --driver kubernetes` with `nodeselector=kubernetes.io/arch=arm64`, rootless, and a PVC cache is the mainstream option. ko is ideal for pure-Go services, with no Dockerfile and no daemon.

### Cited Findings
- Google archived kaniko in June 2025. Chainguard forked it with a maintenance-only focus (dependencies, CVEs, no major features). Chainguard's prebuilt images are reportedly for paying customers only. In Dec 2025 kaniko was placed in Chainguard's EmeritOSS program. Community forks include martizih/kaniko, cloudness-io/kaniko, and osscontainertools/kaniko. — [Chainguard: Fork yeah](https://www.chainguard.dev/unchained/fork-yeah-were-bringing-kaniko-back); [The New Stack](https://thenewstack.io/kaniko-lives-on-chainguard-forks-googles-dumped-tool/); [Chainguard EmeritOSS](https://www.chainguard.dev/unchained/introducing-chainguard-emeritoss); [cloudness-io/kaniko](https://github.com/cloudness-io/kaniko); [osscontainertools/kaniko](https://pkg.go.dev/github.com/osscontainertools/kaniko); [Harness ideas: Kaniko archived](https://ideas.harness.io/feature-request/p/kaniko-project-is-archived-how-do-we-build-images-in-un-privileged-mode)
- **buildx kubernetes driver options:**
  - `namespace`, `replicas`.
  - `loadbalance=sticky|random`; sticky (the default) routes the same context to the same pod for cache reuse.
  - `nodeselector` (for example `kubernetes.io/arch=arm64`).
  - `requests.*` / `limits.*`.
  - `rootless=true`: no privileged pod; needs Kubernetes 1.19+, and an Ubuntu host kernel is recommended.
  - Cache defaults to the pod filesystem. `persistent-volume-claim.requests.storage` creates a StatefulSet with a per-pod PVC cache. `buildkit-root-volume-memory` puts `/var/lib/buildkit` on tmpfs.
  - Push with `docker buildx build --builder=kube -t <reg>/<img> --push .`
  - Multi-arch uses per-arch nodes added with `--append`; QEMU is "much slower".
  - — [Docker docs: Kubernetes driver](https://docs.docker.com/build/builders/drivers/kubernetes/)
- werf is promoted as a kaniko alternative for in-cluster CI builds (vendor-adjacent blog). — [dev.to werf as kaniko alternative](https://dev.to/evgeniy_frolov_0f08da03fb/werf-as-a-kaniko-alternative-for-image-building-in-kubernetes-for-your-ci-d42)

### Inferences
- **How the buildx kubernetes driver connects (background knowledge, not stated on the fetched page):** it reaches buildkitd through the Kubernetes API (exec/port-forward style), so the build context streams laptop → API server → pod. Over Tailscale, the context upload costs the same as a push.
  - A `.dockerignore` and BuildKit's incremental context transfer (it sends only changed files after the first build) matter more than builder location.
- **Rootless BuildKit on AL2023 (inference):** rootless needs unprivileged user namespaces and may need `seccomp`/`apparmor` unconfined annotations. Ubuntu is "recommended", so expect friction on AL2023/Bottlerocket. Privileged buildkitd in a dedicated namespace is the pragmatic choice for an internal dev cluster.
- **Cache strategy (inference):** a PVC-backed StatefulSet (sticky) is simplest. `--cache-to/--cache-from type=registry,ref=<zot>/cache/<svc>` shares cache across replicas and survives builder deletion, but adds push/pull overhead per build.
- **ko (background knowledge, unverified here):** builds Go binaries locally and layers them onto a distroless base without Docker. Defaults to the host arch for `linux/arm64` when set. Pushes directly to `KO_DOCKER_REPO`. `ko resolve`/`ko apply` rewrite `ko://` refs in YAML. For Go services on an arm64 Mac → arm64 Graviton, cross-compiling is native-fast, and only the small app layer is pushed.
- **Depot and other hosted remote builders:** not researched within budget. They need a SaaS registry egress path and add cost, so they don't fit the "no ECR" goal unless they can push into a tailnet registry.

### Gaps
- No fetched source on rootless BuildKit specifically on AL2023 or Bottlerocket.
- ko docs, Depot, Namespace.so, and Docker Build Cloud were not fetched (tool budget).
- Whether Chainguard's kaniko fork images are free in late 2026 is conflicting: the fork is "fully open source", but its images are behind a paywall per third parties.

## Q5. Is local build on arm64 Mac + push over Tailscale good enough?

### Takeaway
Probably yes for the default path. Macs build linux/arm64 natively (no QEMU), so a local build plus an incremental layer push to a tailnet-reachable registry avoids running a builder in-cluster. In-cluster BuildKit is the better fit when context or uplink is the bottleneck (large dependency downloads, slow home uplinks), or for CI-like per-PR builds without a laptop.

### Cited Findings
- Native-arch builds avoid QEMU, which Docker calls "much slower than native builds". — [Docker docs: Kubernetes driver](https://docs.docker.com/build/builders/drivers/kubernetes/)
- An in-cluster builder can be pinned to arm64 nodes via `nodeselector`, and repeat builds reuse cache via sticky load balancing and a PVC. — [Docker docs: Kubernetes driver](https://docs.docker.com/build/builders/drivers/kubernetes/)
- Without a registry, the fallback is `kind load` / `ctr import` of whole tarballs, which Tilt calls "much slower". — [Tilt: Choosing a Local Dev Cluster](https://docs.tilt.dev/choosing_clusters)

### Inferences
Trade-off table (inference):

| | Local build + push (Tailscale) | In-cluster BuildKit (buildx k8s driver) | ko (Go) |
|---|---|---|---|
| Complexity | Lowest: Docker/OrbStack + registry | Builder pods, PVCs, privileged/rootless choices | Lowest for Go |
| Upload per iteration | Changed layers only | Changed context files only | App layer only (a few MB) |
| Dependency downloads (go mod, npm) | Over laptop network | Over AWS network (fast) | Laptop (module cache) |
| Cache | Laptop-local, per-developer | Shared and persistent in cluster | Go build cache local |
| Works without laptop (PR bots) | No | Yes | Yes, if run in CI |

- Suggested k8scmdr default: detect Go services → ko. Otherwise local `docker buildx build --platform linux/arm64 --push` to the tailnet registry. Offer an opt-in `--remote-build` that creates a buildx kubernetes builder (arm64 nodeSelector, PVC cache) for large builds or per-PR automation.
- Tailscale throughput: DERP-relayed vs direct WireGuard paths differ a lot. If the laptop gets a direct connection to a subnet router or node, pushes run near line rate. If relayed via DERP, they can be much slower. Not measured here.

### Gaps
- No benchmark found comparing laptop push over Tailscale vs in-cluster BuildKit for typical image sizes.

## Q6. Image GC / cleanup when sandboxes are deleted

### Takeaway
Two layers need cleanup: registry storage and node containerd caches. Registry: namespace repos per sandbox, delete manifests via the API on teardown, and let the registry's GC reclaim blobs (Zot: built-in GC and retention; distribution: offline `garbage-collect`, with care around `--delete-untagged`). Node caches are handled by kubelet image GC thresholds.

### Cited Findings
- Zot includes garbage collection, dedupe, and retention policies. — [zot docs v2.1.24](https://zotregistry.dev/v2.1.24/)
- distribution GC:
  - Images can be referenced by digest, so normal GC won't remove manifests still referenced. `--delete-untagged` removes manifests with no tag.
  - Safe practice: dry-run first and stop writers during GC.
  - — [DigitalOcean cleanup](https://docs.digitalocean.com/products/container-registry/how-to/clean-up-container-registry); [OneUptime 2026-11-20](https://oneuptime.com/blog/post/2026-11-20-distribution-registry-safe-garbage-collection/view)
- Third-party pruners exist for distribution (for example the GitLab docker-distribution-pruner). — [docker-distribution-pruner](https://godoc.org/gitlab.com/gitlab-org/docker-distribution-pruner)
- In the k3s embedded mirror, images shared between nodes persist in each node's containerd store, and tags can be poisoned across nodes, so prefer digests. — [k3s embedded registry mirror](https://docs.k3s.io/installation/registry-mirror)
- Spegel needs `discard_unpacked_layers = false`, which means nodes keep compressed layers on disk in addition to unpacked snapshots. That raises node disk use. — [spegel getting started](https://spegel.dev/docs/getting-started/)

### Inferences
- **Teardown sequence for k8scmdr (inference):**
  1. Delete the namespace or sandbox.
  2. Enumerate `/v2/<sandbox-id>/*/tags/list` and send `DELETE /v2/<repo>/manifests/<digest>` (requires delete enabled on distribution: `REGISTRY_STORAGE_DELETE_ENABLED=true`, background knowledge).
  3. Rely on Zot's periodic GC, or a CronJob running distribution `garbage-collect` in a maintenance window.
  4. Add a TTL-style retention policy as a safety net for orphaned sandboxes, for example keep a repo only if pulled within N days.
- **Node cache:** kubelet image GC (`imageGCHighThresholdPercent` / `imageGCLowThresholdPercent`, plus `imageMaximumGCAge` in newer Kubernetes) handles node disk. Tagging sandbox images with unique tags (git SHA) and `imagePullPolicy: IfNotPresent` avoids stale-`latest` problems, which also matters for the k3s embedded mirror's `latest` caveat.
- For the k3s-on-EC2 path, the whole instance (and its registry) is deleted with the sandbox, so GC is moot there.

### Gaps
- Exact Zot retention config keys and whether its GC runs fully online under concurrent pushes were not fetched.
- The `imageMaximumGCAge` kubelet field's GA status in the EKS versions current in late 2026 was not verified.
