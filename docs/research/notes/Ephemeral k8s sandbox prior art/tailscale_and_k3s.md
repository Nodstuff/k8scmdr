# Tailscale Kubernetes operator for per-sandbox endpoints, and k3s on EC2 as disposable sandboxes (as of Dec 2026)

Versions checked on 2026-12-08: latest tailscale release `v1.106.4` (published 2026-12-04, [GitHub API](https://api.github.com/repos/tailscale/tailscale/releases/latest)); latest k3s `v1.37.3+k3s1` (published 2026-12-02, [GitHub API](https://api.github.com/repos/k3s-io/k3s/releases/latest)). Tailscale moved its docs from `tailscale.com/kb/NNNN` to `tailscale.com/docs/...` in 2026. Old KB URLs still resolve, but some now serve trimmed overview pages.

## Q1. How the operator exposes services, and what each exposure creates on the tailnet

### Takeaway
The operator has two modes. **Standalone** runs one proxy Pod per Ingress or Service, and each Pod is a new tagged tailnet device. **HA / ProxyGroup** runs a fixed set of N proxy devices (default 2), and every Ingress or Service behind it becomes a new **Tailscale Service** (a VIP plus a MagicDNS name such as `pr-1234-orders.<tailnet>.ts.net`), not a new device. For many short-lived per-PR hostnames, the ProxyGroup path is the one that adds no devices per sandbox and needs no approval per sandbox.

### Cited Findings
- L7 exposure uses an `Ingress` with `ingressClassName: tailscale`, served through Tailscale Serve. L3 exposure uses a `Service` with the annotation `tailscale.com/expose: "true"`, or `type: LoadBalancer` with `loadBalancerClass: tailscale`. Both work in standalone mode (one proxy Pod) or HA mode (a ProxyGroup). Tailscale "recommends high availability mode for production use cases." — [Tailscale: Cluster ingress](https://tailscale.com/kb/1439/kubernetes-operator-cluster-ingress)
- Standalone L7 creates a config/state Secret, a single-replica StatefulSet proxy Pod, and "a MagicDNS name with a valid TLS certificate for each Ingress." Standalone L3 uses iptables/nftables DNAT from the proxy's tailnet IP to the Service's cluster IP. — [Tailscale: Cluster ingress](https://tailscale.com/kb/1439/kubernetes-operator-cluster-ingress)
- For an Ingress in standalone mode, "The Operator provisions a new Tailscale node in your tailnet." — [Tailscale: Operator quickstart](https://tailscale.com/docs/kubernetes-operator/quickstart)
- HA mode creates per-replica config Secrets, a ConfigMap with the Serve config or DNAT rules, the ProxyGroup, and "a Tailscale Service for the Ingress ProxyGroup." You enable it with the annotation `tailscale.com/proxy-group` on the Ingress or Service. — [Tailscale: Cluster ingress](https://tailscale.com/kb/1439/kubernetes-operator-cluster-ingress)
- A ProxyGroup is a StatefulSet of proxy replicas (default 2) of type `ingress`, `egress` or `kube-apiserver`. "A single `ProxyGroup` can handle traffic for multiple Kubernetes `Service` or `Ingress` resources." From operator 1.106 the StatefulSet uses `Parallel` pod management. — [Tailscale: ProxyGroup concepts](https://tailscale.com/docs/kubernetes-operator/concepts/proxygroup.md)
- "For each HA Service or Ingress exposed on a ProxyGroup, the Kubernetes operator creates a Tailscale Service. Each ProxyGroup proxy advertises the Tailscale Service." The Ingress `tls.hosts` field sets the MagicDNS name. HA ingress via ProxyGroup needs Tailscale 1.84 or later. — [Tailscale docs, search summary of ProxyGroup/RBAC/tags pages](https://tailscale.com/docs/kubernetes-operator/reference/tags.md)
- Operator source (`main`): the HA Ingress reconciler names the Tailscale Service `svc:<hostname>`. Changing the hostname deletes the old Tailscale Service and creates a new one. If a Tailscale Service with the same name already exists and another owner holds it, the operator errors out: "you can either manually delete the existing Tailscale Service or choose a different MagicDNS name at `.spec.tls.hosts[0]`". This means **one hostname per Ingress** (`tls.hosts[0]`). On deletion the operator cleans up the Tailscale Service and the cert Secret and RBAC. — [tailscale/tailscale cmd/k8s-operator/ingress-for-pg.go](https://github.com/tailscale/tailscale/blob/main/cmd/k8s-operator/ingress-for-pg.go)
- Tailscale Services consist of "a MagicDNS name, a TailVIP (Tailscale Virtual IP address), a resource definition, and one or more back-end hosts." Hosts must have tag-based identity. TCP only. Needs v1.86.0 or later. Page last validated Oct 7, 2026. — [Tailscale: Services](https://tailscale.com/kb/1552/tailscale-services)
- Default tags: devices and Tailscale Services get `tag:k8s`. You can override the Service tag with the annotation `tailscale.com/tags` on the Service or Ingress, and the device tags with `ProxyGroup.spec.tags`. — [Tailscale: Tag customization](https://tailscale.com/docs/kubernetes-operator/reference/tags.md)

### Inferences
- Lowest-friction pattern: install one `ingress`-type ProxyGroup per cluster once (in shared EKS, and in each k3s box if that box runs the operator). Each sandbox then creates a standard k8s `Ingress` with `ingressClassName: tailscale`, `tailscale.com/proxy-group: <pg>` and `tls.hosts: [pr-1234-orders]`. Each one adds a Tailscale Service, not a device, so the devices count and the tagged-resource billing stay flat.
- Ingress names must be unique per tailnet: `svc:<hostname>` is tailnet-global, so two clusters cannot both claim `pr-1234-orders`. k8scmdr should own a naming scheme that includes the cluster or env when several clusters exist.
- Standalone mode, with one proxy per Ingress or Service, also needs no per-sandbox approval (see Q2), but each exposure adds a tagged device. That device counts against the 50 included tagged resources (see Q4), so it is worse at scale.

### Gaps
- No documented upper limit on Tailscale Services per ProxyGroup or per tailnet.
- No doc says whether a single HA Ingress can carry multiple `tls.hosts`. The source reads only `tls.hosts[0]`, so plan on one hostname per Ingress.

## Q2. What IT/admin must do once, and what never needs approval per sandbox

### Takeaway
One-time setup by an Owner, Admin or IT admin: enable HTTPS and MagicDNS, add `tagOwners` for `tag:k8s-operator` and `tag:k8s`, add `autoApprovers.services` (for example `"svc:*": ["tag:k8s"]` or a narrower prefix), add grants letting reviewers reach `tag:k8s` or `svc:` destinations, and create an OAuth client / trust credential with Devices Core, Auth Keys and Services write scopes, tagged `tag:k8s-operator`. After that, no Tailscale admin approval is needed per sandbox. The operator mints auth keys marked `Preauthorized = true`, and Service advertisements are auto-approved by policy. Answer to "Would IT need to approve all of these new ones?": **No, if the policy above is in place. Otherwise yes**: Service-host advertisements need manual admin approval by default.

### Cited Findings
- Required policy: `"tagOwners": {"tag:k8s-operator": ["autogroup:admin"], "tag:k8s": ["tag:k8s-operator"]}`, plus `autoApprovers.services` for `tag:k8s`, a grant for `tcp:443` to `tag:k8s-operator`, and an optional `funnel` nodeAttr. Prerequisite: HTTPS enabled for the tailnet. — [Tailscale: Operator quickstart](https://tailscale.com/docs/kubernetes-operator/quickstart)
- OAuth client scopes for the operator: "General > Services: Read and Write; Devices > Core: Read and Write; Keys > Auth Keys: Read and Write; Tag: `tag:k8s-operator`." These are stored in the Secret `operator-oauth` in namespace `tailscale`. — [Tailscale: Operator quickstart](https://tailscale.com/docs/kubernetes-operator/quickstart)
- The operator mints proxy keys with `caps.Devices.Create.Reusable = false`, `caps.Devices.Create.Preauthorized = true` and the proxy tags. Proxy devices are therefore pre-approved even when device approval is on. — [tailscale/tailscale cmd/k8s-operator/sts.go `newAuthKey`](https://github.com/tailscale/tailscale/blob/main/cmd/k8s-operator/sts.go)
- When the owning resource is removed, the operator deletes standalone proxy devices through the API (`tsClient.Devices().Delete`). — [tailscale/tailscale cmd/k8s-operator/sts.go](https://github.com/tailscale/tailscale/blob/main/cmd/k8s-operator/sts.go)
- Tailscale Services: "Tailscale clients can advertise new Service hosts, but administrators must approve or deny new advertisements." Approvers are Owners, Admins, Network admins and IT admins. An `autoApprovers` entry mapping `svc:<name>` or a tag to allowed host tags makes "the host ... automatically approved." Services can be grant destinations, for example `autogroup:member` → `svc:web-server:443`. — [Tailscale: Services](https://tailscale.com/kb/1552/tailscale-services)
- Device approval: "A device awaiting approval cannot send or receive traffic." Pre-approved auth keys "automatically approve devices for which the auth key is used." Only Owner, Admin, IT admin or Network admin can generate them. Approval can be automated through a `nodeNeedsApproval` webhook plus the device authorization API. — [Tailscale: Device approval](https://tailscale.com/docs/features/access-control/device-management/device-approval)
- OAuth clients: "All auth keys created from an OAuth client must use tags." Devices registered with OAuth credentials are tag-owned. Only Owners, Admins, Network admins and IT admins can create clients, and a Network admin cannot grant `devices:core`. You can pass the client secret straight to `tailscale up --auth-key='${SECRET}?ephemeral=false&preauthorized=true' --advertise-tags=tag:ci`. Defaults are `ephemeral=true` and `preauthorized=false`. — [Tailscale: OAuth clients](https://tailscale.com/docs/features/oauth-clients)
- Workload identity federation (no long-lived secret): `tailscale up --client-id=$ID --audience=$AUD --advertise-tags=tag:...`. `--audience` with automatic token discovery needs v1.94.0 or later; `--client-id`/`--id-token` need v1.90.1 or later. On AWS this needs IAM outbound identity federation enabled once per account (`aws iam enable-outbound-web-identity-federation`) and an instance role allowed `sts:GetWebIdentityToken`. — [Tailscale: Workload identity federation (AWS tab)](https://tailscale.com/docs/features/workload-identity-federation?tab=aws). Feb 2026 blog calls it GA; the docs page still said beta in search snippets — [Tailscale blog](https://tailscale.com/blog/workload-identity-ga). The operator also supports WIF — [Tailscale: Operator WIF](https://tailscale.com/docs/kubernetes-operator/manage-and-configure/workload-identity-federation)

### Inferences
- **One-time IT checklist** (one change request):
  1. Enable HTTPS certs and MagicDNS.
  2. Add `tagOwners` for `tag:k8s-operator`, `tag:k8s` and a `tag:k8scmdr-sandbox` for EC2 boxes.
  3. Add `autoApprovers.services`, scoped by a tag such as `tag:k8scmdr-sandbox`, or `svc:*` → `tag:k8s` if IT accepts the broad scope.
  4. Add grants: reviewers' group → `tag:k8s` / `svc:` services on 443, and devs → the API-server proxy.
  5. Create one OAuth client per EKS operator install, plus one for EC2 sandbox bootstrap (`auth_keys` scope, tag `tag:k8scmdr-sandbox`), or set up a WIF trust credential for the AWS account instead of a secret.
- **Never needs IT afterwards:** new Ingresses or Tailscale Services, new hostnames, new standalone proxy devices, new EC2 nodes joining with the tagged pre-authorized credential, and deletions.
- **Gotcha:** if the tailnet uses device approval and the EC2 bootstrap omits `preauthorized=true`, every box sits in "Needs approval". If `autoApprovers.services` is missing, every PR hostname waits in the admin console. Those two settings are where "IT approves each one" would come from.

### Gaps
- Whether `ephemeral` and `preauthorized` URL parameters apply to the WIF `--audience` auto-discovery path is not stated in the docs.

## Q3. Let's Encrypt / ts.net cert rate limits with many short-lived hostnames

### Takeaway
Each tailnet (`<tailnet>.ts.net`) is its own registered domain for Let's Encrypt, because ts.net is on the Public Suffix List. The limit is **50 new certificates per week per tailnet**, and every new per-PR hostname uses one. A busy PR flow (more than about 50 new hostnames a week across the whole tailnet, counting every other team's `tailscale cert`/Serve use) will hit it. Mitigations: reuse stable hostnames, use LE staging for non-reviewer sandboxes, share the ACME account, or request an LE limit increase for the tailnet.

### Cited Findings
- "50 certificates per week: Unique hostnames per tailnet". "5 duplicate certificates per week" (the same hostname across clusters). Existing certs keep working, but new issuance fails until the window passes. "Nothing exempts *initial* issuance from rate limits." The page recommends weekly batches under 50. — [Tailscale: LE rate limits with the operator](https://tailscale.com/docs/kubernetes-operator/manage-and-configure/lets-encrypt-rate-limits.md) (validated Jul 2026)
- Renewals are exempt only when done with the same ACME account. Enable `operatorConfig.sharedACMEAccountKey: true` (Helm), or the annotation `tailscale.com/share-acme-account: "true"` per ProxyGroup. The key is stored in the Secret `tailscale-acme-accounts`, which has a finalizer and survives `helm uninstall`. `ProxyClass.useLetsEncryptStagingEnvironment: true` keeps test certs off the production limit, but browsers do not trust them. — [same page](https://tailscale.com/docs/kubernetes-operator/manage-and-configure/lets-encrypt-rate-limits.md)
- LE staff on a forum thread: ts.net is on the Public Suffix List, so each tailnet name is rate-limited as its own domain. A tailnet-level limit adjustment can be approved, though in that thread it took a re-deploy on LE's side to take effect. — [LE community thread](https://community.letsencrypt.org/t/rate-limit-adjustment-was-approved-by-lets-encrypt-but-the-default-50-cert-limit-is-still-being-enforced-on-our-domain/248402)
- Requesting certs too often can force a wait of about 34 hours before retrying. — [Tailscale: Enabling HTTPS](https://tailscale.com/docs/how-to/set-up-https-certificates)
- With HA, port 443 is advertised only once certs exist ("If TLS certs have not been issued (yet), do not set port 443"). The first request to a new hostname therefore waits for issuance. — [ingress-for-pg.go](https://github.com/tailscale/tailscale/blob/main/cmd/k8s-operator/ingress-for-pg.go)

### Inferences
- Design options for k8scmdr:
  - Use **stable, reused hostnames per slot** (for example `sbx-orders-07`) and map PRs onto slots, so recreated sandboxes re-use or renew certs instead of issuing new ones. This conflicts with the `pr-1234-orders` naming wish.
  - Mint a pretty hostname only when a sandbox is marked "for review". Otherwise use plain HTTP over the tailnet (WireGuard already encrypts it) or LE staging.
  - Ask IT to file an LE rate-limit adjustment for `<tailnet>.ts.net` if volume needs it.
- The 50/week budget is shared tailnet-wide, so other teams' Serve, Funnel or cert use competes with k8scmdr.
- Deleting and recreating the same hostname within a week counts toward the "5 duplicate" limit.

### Gaps
- No Tailscale-side wildcard-cert option for ts.net subdomains was found. Unknown whether Tailscale plans one.

## Q4. Device counts, pricing, and stale-device cleanup (ephemeral nodes)

### Takeaway
User devices are unlimited. **Tagged resources** (every operator proxy, every EC2 k3s box) get 50 included, then cost $1/month each. Ephemeral nodes draw from a monthly minute pool (1,000 min on Personal/Standard, 10,000 on Premium); after 4 hours one is billed as a normal tagged resource. Ephemeral nodes are auto-removed 30–60 minutes after their last activity. ProxyGroup + Tailscale Services keeps the device count flat regardless of how many sandboxes exist.

### Cited Findings
- Plans: Personal $0 (up to 6 users), Standard $8/user/month, Premium $18/user/month, Enterprise custom. All have unlimited user devices and 50 tagged resources included. Extra tagged resources cost $1/month each, bought as an add-on, and the count "do[es] not automatically rise or fall with usage." Ephemeral minutes: 1,000/month on Personal and Standard, 10,000 on Premium. An ephemeral device "in the tailnet for more than four hours ... is counted as a standard tagged resource." — [Tailscale pricing](https://tailscale.com/pricing)
- The operator is "available for all plans." — [Tailscale: Kubernetes operator](https://tailscale.com/kb/1236/kubernetes-operator)
- Ephemeral nodes are "auto-removed anywhere normally from 30 to 60 minutes after the last activity". `tailscale logout` removes one immediately. With `--state=mem:` (v1.30 or later), tailscaled logs out on exit. Each new ephemeral node gets a new IP. — [Tailscale: Ephemeral nodes](https://tailscale.com/docs/features/ephemeral-nodes)
- The pricing page does not mention any limit on the number of Tailscale Services. — [Tailscale pricing](https://tailscale.com/pricing)

### Inferences
- EC2 k3s boxes should join as **ephemeral + preauthorized + tagged**. If the instance is terminated without logging out, the device disappears within about an hour. Running `tailscale logout` in a shutdown hook makes removal immediate.
- Sandboxes living more than 4 h are billed as tagged resources. 20 concurrent EC2 sandboxes plus a few proxy devices fit inside the 50 included. Standalone-per-service proxies (for example 5 services × 20 PRs) would not.
- The 1,000 ephemeral minutes on Standard is about 16 h/month total, so it only stretches to many short boxes.

### Gaps
- Whether Tailscale Services themselves are ever billed was not found. The pricing page is silent on it.

## Q5. Kubernetes API server proxy (kubeconfig over Tailscale)

### Takeaway
The operator can run an API-server proxy in two places: in-process for a quick single-replica setup, or as a `kube-apiserver`-type ProxyGroup for HA. Then `tailscale configure kubeconfig https://<name>.<tailnet>.ts.net` writes the kubeconfig. In `auth` mode the proxy impersonates the caller's tailnet identity, so normal k8s RBAC applies to Tailscale users and groups.

### Cited Findings
- Modes: `auth` (impersonation; needs `apiServerProxyConfig.allowImpersonation="true"` and RBAC bindings such as `kubectl create clusterrolebinding ... --user="alice@example.com" --clusterrole=view`) and `noauth` (Tailscale for connectivity only; auth through cloud IAM). — [Tailscale: API server over Tailscale](https://tailscale.com/docs/kubernetes-operator/api-server-access/setup-api-over-tailscale.md)
- HA: a ProxyGroup with `type: kube-apiserver`, `replicas: 2`, `kubeAPIServer.mode: auth`. The hostname defaults to the ProxyGroup name and is overridable through `spec.kubeAPIServer.hostname`. Policy needs a grant for tcp:80/443 and `autoApprovers.services: {"svc:*": ["tag:k8s"]}`. Then run `tailscale configure kubeconfig https://my-cluster.tailxyz.ts.net`. — [same page](https://tailscale.com/docs/kubernetes-operator/api-server-access/setup-api-over-tailscale.md)
- The quickstart installs it with `--set-string apiServerProxyConfig.mode="true"`, and its demo creates a ClusterRoleBinding granting the tailnet user `cluster-admin`, with the warning "Do not run this against production clusters." — [Tailscale: Operator quickstart](https://tailscale.com/docs/kubernetes-operator/quickstart)

### Inferences
- In shared EKS, one API-server proxy per cluster (set up once) plus namespace-scoped RoleBindings for the sandbox owner gives per-developer access without handing out AWS IAM. k8scmdr creates the RoleBinding when it creates the namespace.
- On a k3s EC2 box, the simplest path skips the operator's proxy: tailscaled runs on the host, the k3s API is reached directly at `https://<box>.<tailnet>.ts.net:6443` (add `--tls-san <box>.<tailnet>.ts.net` and the Tailscale IP), and the kubeconfig is pulled from `/etc/rancher/k3s/k3s.yaml` with the server URL rewritten.

### Gaps
- Docs don't state the minimum operator version for a `kube-apiserver` ProxyGroup.

## Q6. k3s on EC2 as a disposable sandbox: flow, time to ready, cost, cleanup guarantees

### Takeaway
A Graviton instance (t4g.medium/large or m8g.large) with user-data does the setup. The user-data installs tailscale, joins as ephemeral + preauthorized + tagged (or via AWS WIF), and installs k3s with `--tls-san` for the tailnet name (plus `--disable=traefik,servicelb` if the Tailscale operator or a custom ingress handles exposure). k8scmdr then fetches the kubeconfig over tailnet SSH or from SSM/S3. Layer the cleanup guarantees:
1. `InstanceInitiatedShutdownBehavior=terminate` plus an in-guest `shutdown -h +TTL`.
2. An `expires-at` tag swept by a scheduled Lambda.
3. Tailscale ephemeral auto-removal for the device.

### Cited Findings
- k3s supports arm64. Minimum server is 2 cores / 2 GB RAM (agent 1 core / 512 MB). SSD recommended because the datastore is write-heavy. — [k3s requirements](https://raw.githubusercontent.com/k3s-io/docs/main/docs/installation/requirements.md)
- Packaged AddOns deploy by default: `coredns`, `traefik`, `local-storage` (local-path-provisioner, default path `/var/lib/rancher/k3s/storage`), `metrics-server`, plus the embedded `servicelb`. Disable with `--disable=traefik,servicelb,...`, which actively uninstalls them. — [k3s packaged components](https://raw.githubusercontent.com/k3s-io/docs/main/docs/installation/packaged-components.md); [k3s server CLI](https://raw.githubusercontent.com/k3s-io/docs/main/docs/cli/server.md)
- Traefik deploys a LoadBalancer Service on ports 80/443. ServiceLB uses all nodes by default, so "ports 80 and 443 will not be usable for other HostPort or NodePort pods". To customize, use a `HelmChartConfig` and do not edit `traefik.yaml`, which k3s overwrites. **Breaking change (June 2026 releases v1.33.13 / v1.34.9 / v1.35.6 / v1.36.2):** Traefik chart v40 moved `service.type` to `service.spec.type`, and the old key is silently ignored. Gateway API CRDs are installed via Traefik. Releases before April 2026 removed Gateway API CRDs when Traefik was disabled. — [k3s networking services](https://raw.githubusercontent.com/k3s-io/docs/main/docs/networking/networking-services.md)
- Kubeconfig is written to the host as root, mode 600 by default. `--write-kubeconfig-mode 644` / `--write-kubeconfig-group` relax that. `--tls-san` adds hostnames/IPs to the API cert; `--tls-san-security` (default true) refuses unexpected SANs. — [k3s server CLI](https://raw.githubusercontent.com/k3s-io/docs/main/docs/cli/server.md)
- k3s has built-in experimental Tailscale integration: `--vpn-auth="name=tailscale,joinKey=$AUTH_KEY"` (since v1.27.3/v1.26.6/v1.25.11). It is aimed at multi-node meshes, and docs say to approve the node and subnet in the admin console "if not already approved through autoApprovers". — [k3s distributed/multicloud](https://raw.githubusercontent.com/k3s-io/docs/main/docs/networking/distributed-multicloud.md)
- Instance-initiated shutdown: by default, an OS `shutdown`/`poweroff` on an EBS-backed instance **stops** it. Set `InstanceInitiatedShutdownBehavior=terminate` (at launch or with `aws ec2 modify-instance-attribute --instance-initiated-shutdown-behavior terminate`) to terminate instead. `halt` does not trigger it. The setting does not apply to `StopInstances` from the API or console. EBS volumes with DeleteOnTermination are deleted. — [AWS: Change instance initiated shutdown behavior](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/Using_ChangingInstanceInitiatedShutdownBehavior.html)
- IMDSv2: with account default IMDSv2, new instances get `HttpTokens=required` and hop limit 2. With "no preference" the hop limit is 2 only if the AMI has `ImdsSupport: v2.0`, otherwise 1. "In a container environment, when IMDSv2 is required, we recommend setting the hop limit to `2`." Launch flag: `--metadata-options "HttpEndpoint=enabled,HttpTokens=required,HttpPutResponseHopLimit=2"`. Disabling IMDS also disables user data. — [AWS: Configure IMDS for new instances](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/configuring-IMDS-new-instances.html)
- Spot: EC2 gives a 2-minute interruption notice through instance metadata and EventBridge, with no lead time if the interruption behavior is hibernate. A rebalance recommendation is an earlier risk signal. — [AWS: Spot interruption notices](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/spot-instance-termination-notices.html); [AWS: Managing Spot interruptions](https://docs.aws.amazon.com/aws-technical-content/latest/cost-optimization-leveraging-ec2-spot-instances/managing-instance-termination.html)
- On-demand us-east-1 (Linux): t4g.medium $0.0336/h, t4g.large $0.0672/h, t4g.xlarge $0.1344/h, m7g.large $0.0816/h, m8g.large about $0.090/h (spot about $0.043), m8g.xlarge about $0.180/h (spot about $0.106). — [instances.vantage.sh](https://instances.vantage.sh/aws/ec2/t4g.medium) (third-party aggregator of the AWS price list, fetched 2026-12-08)
- AWS WIF lets the box join Tailscale with an instance role instead of a baked secret (see Q2). — [Tailscale: WIF AWS](https://tailscale.com/docs/features/workload-identity-federation?tab=aws)

### Inferences
- **Suggested user-data flow:**
  1. Install tailscale (or bake it into a custom AL2023/Ubuntu arm64 AMI).
  2. Run `tailscale up --auth-key="$KEY?ephemeral=true&preauthorized=true" --advertise-tags=tag:k8scmdr-sandbox --hostname=sbx-<id> --ssh`. The key comes from SSM Parameter Store via the instance role, or the box uses WIF `--client-id/--audience`.
  3. Run `curl -sfL https://get.k3s.io | INSTALL_K3S_EXEC="server --tls-san sbx-<id>.<tailnet>.ts.net --tls-san $(tailscale ip -4) --disable=traefik --disable=servicelb --write-kubeconfig-mode 600" sh -`.
  4. Run `shutdown -h +<TTL>`.
  5. k8scmdr polls the tailnet for the device, then `tailscale ssh` (or SSM) to `cat /etc/rancher/k3s/k3s.yaml` and rewrites `server:` to the tailnet name.
- Exposure on k3s boxes: either install the Tailscale operator in the box (same ProxyGroup pattern; the box's operator needs its own OAuth client or WIF) or use `tailscale serve` on the host to the k3s NodePort/Ingress. The latter adds no extra devices, and the Service needs `autoApprovers` if it uses `--service=`.
- Cleanup guarantee stack: an in-guest timer plus terminate-on-shutdown handles the happy path. A Lambda on an EventBridge schedule terminating instances whose `k8scmdr:expires-at` tag is past covers hung guests and cases where the `StopInstances` API was used. Spot interruption terminates the box anyway. Ephemeral Tailscale nodes vanish 30–60 min after the box dies.
- Time to ready: no authoritative benchmark found. Expect EC2 boot plus cloud-init to reach k3s running in roughly 1–2 minutes on Graviton, plus image pulls for workloads. A pre-baked AMI with k3s airgap images and tailscale cuts this. Treat as an estimate to measure.
- Cost: a t4g.large sandbox running 8 h/day × 22 days costs about $11.8/month on-demand, plus EBS. Spot about halves m8g costs. Interruptions are acceptable for disposable sandboxes but lose state.

### Gaps
- No primary-source measurement of k3s-on-EC2 cold-start time was found.
- No AWS-documented interplay between Spot and `InstanceInitiatedShutdownBehavior=terminate` was verified in this pass.
- EBS gp3 pricing was not fetched.
