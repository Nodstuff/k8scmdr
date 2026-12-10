# Per-sandbox data provisioning and sandbox lifecycle cleanup (k8scmdr), as of Dec 2026

Scope: the three data modes (seed / clone / shared read-only), isolation for non-Postgres backing services, Helm-hook seeding, and TTL/reaper prior art. Research date 2026-12-08. Items marked **[older]** predate 2026 or come from older doc versions.

## Postgres CREATE DATABASE ... TEMPLATE (clone mode, in-instance)

### Takeaway
TEMPLATE cloning is the cheapest "clone" mode when sandboxes share one Postgres instance per golden DB. Use `STRATEGY FILE_COPY` for large templates (constant-ish time on CoW filesystems, but it forces two checkpoints). Keep the default `WAL_LOG` for small templates. The hard constraint is that nothing else may be connected to the template, so the golden DB must be a dedicated, connection-locked template, not a live database.

### Cited Findings
- Current docs are PostgreSQL 19 (released 2026-11-19). `WAL_LOG` copies "block by block and each block will be separately written to the write-ahead log. This is the most efficient strategy in cases where the template database is small, and therefore it is the default." — [PostgreSQL docs: CREATE DATABASE](https://www.postgresql.org/docs/current/sql-createdatabase.html)
- `FILE_COPY` writes one small WAL record per tablespace, which represents a filesystem-level directory copy. It "reduce[s] the write-ahead log volume substantially, especially if the template database is large". It also "forces the system to perform a checkpoint both before and after the creation of the new database," which "may have a noticeable negative impact on overall system performance". — [PostgreSQL docs](https://www.postgresql.org/docs/current/sql-createdatabase.html)
- "FILE_COPY strategy is affected by the file_copy_method setting." — [PostgreSQL docs](https://www.postgresql.org/docs/current/sql-createdatabase.html)
- Restriction: "no other sessions can be connected to the template database while it is being copied. CREATE DATABASE will fail if any other connection exists when it starts; otherwise, new connections to the template database are locked out until CREATE DATABASE completes." — [PostgreSQL docs](https://www.postgresql.org/docs/current/sql-createdatabase.html)
- `allowconn=false` blocks all connections. `istemplate=true` lets any role with CREATEDB clone the database; otherwise only superusers or the owner can. — [PostgreSQL docs](https://www.postgresql.org/docs/current/sql-createdatabase.html)
- STRATEGY was introduced in PG15, and WAL_LOG is the default. Vendor benchmark on a 30 GB DB: WAL_LOG clone took 18 s, while FILE_COPY on a CoW filesystem ("instant clone") took about 200 ms constant time with no extra storage overhead. — [Pigsty: Clone Database](https://doc.pigsty.io/docs/pgsql/backup/database); [Pigsty: Clone](https://pigsty.io/docs/pgsql/admin/clone) (single vendor benchmark; treat as indicative)

### Inferences
- Golden-template recipe: restore or migrate into `golden_<svc>`, then run `ALTER DATABASE golden_<svc> WITH ALLOW_CONNECTIONS false IS_TEMPLATE true`. The reaper/creator then runs `CREATE DATABASE sbx_<id> TEMPLATE golden_<svc> STRATEGY ...`. To refresh, build `golden_<svc>_v2` and swap the name the creator uses; do not mutate the live template, because it can't have connections. This is the same pattern test frameworks use (template-per-schema, one DB per test).
- On EBS-backed volumes (ext4/xfs on EBS, with no reflink between datasets), FILE_COPY becomes a real byte copy plus two checkpoints. The ~200 ms number needs a CoW filesystem such as ZFS, btrfs or XFS-reflink with `file_copy_method=clone`. On plain EBS, expect copy time to scale with DB size.
- Concurrent sandbox creation from one template serializes on the template lock, and FILE_COPY checkpoints hurt every other sandbox on the same instance. Rate-limit creates per instance.
- Isolation is DB-level only: shared CPU, I/O, `max_connections` and one blast radius. That fits the "80% isolation is fine" bar.

### Gaps
- Could not fetch the `file_copy_method` docs (postgresqlco.nf returned 403). From training knowledge, not verified here: PG18 added `file_copy_method = copy | clone`, where `clone` uses OS file cloning (e.g. `copy_file_range`/reflink on Linux, `clonefile` on macOS). Verify in the runtime-config-resource docs.
- No independent benchmark of WAL_LOG vs FILE_COPY on EBS gp3 found.

## CSI snapshots on EKS (EBS CSI) and fast-clone storage alternatives

### Takeaway
EBS snapshot → PVC restore creates the volume quickly, but blocks lazy-load from S3. First-read latency is tens of ms per block until the volume is initialized, which is bad for a Postgres that will scan. Fixes: Fast Snapshot Restore (per-snapshot, per-AZ, billed hourly, credit-limited) or the newer Provisioned Volume Initialization Rate (100–300 MiB/s, exposed in the EBS CSI StorageClass as `volumeInitializationRate`). EBS volumes are AZ-bound, so restored PVCs pin the pod's AZ. Node-local CoW engines (OpenEBS ZFS LocalPV, TopoLVM) give near-instant clones but tie data to one node.

### Cited Findings
- Snapshot data is lazy-loaded into a new EBS volume. Read latency is reported at about 70–90 ms during initialization, dropping to single-digit ms after pre-warm. — [AWS Storage Blog: I/O latency restoring EBS volumes](https://aws.amazon.com/blogs/storage/addressing-i-o-latency-when-restoring-amazon-ebs-volumes-from-ebs-snapshots)
- Manual full-read pre-warm (fio) took about 7 hours for one large volume in an AWS example. — [AWS Storage Blog](https://aws.amazon.com/blogs/storage/addressing-i-o-latency-when-restoring-amazon-ebs-volumes-from-ebs-snapshots)
- FSR "eliminates the latency of I/O operations on a block when it is accessed for the first time". It is enabled per snapshot per AZ, and the number of fully-initialized volumes is governed by volume creation credits. It is not supported on Outposts, Local Zones or Wavelength. — [AWS docs: EBS fast snapshot restore](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-fast-snapshot-restore.html); [AWS docs: FSR volume creation credits](https://docs.aws.amazon.com/ebs/latest/userguide/volume-creation-credits.html)
- FSR must be enabled before volume creation and in the same AZ, and only helps once the snapshot is in the "enabled" state. — [AWS Knowledge Center: slow volume FSR](https://aws.amazon.com/premiumsupport/knowledge-center/ebs-slow-volume-fsr-snapshot/)
- Provisioned Rate for Volume Initialization (announced May 2025) lets you request 100–300 MiB/s when creating a volume from a snapshot. AWS lists EKS volumes created by the EBS CSI driver as a supported path. It is set at creation time. — [AWS What's New 2025-05](https://aws.amazon.com/about-aws/whats-new/2025/05/ebs-provisioned-rate-volume-initialization); [AWS docs: Initialize EBS volumes](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-initialize.html); [re:Post: which initialization option](https://repost.aws/articles/ARvlEry_OvRYC6rGfIt1BStA/which-ebs-volume-initialization-option-should-i-choose-for-my-volume-created-from-a-snapshot)
- EBS CSI StorageClass parameter `volumeInitializationRate` (integer, MiB/s, no default): "When creating a volume from a snapshot, this parameter can be used to request a provisioned initialization rate". `trimOnAttach` can't be used when cloning, and multi-AZ volumes are not supported for volume clones. — [aws-ebs-csi-driver docs/parameters.md](https://github.com/kubernetes-sigs/aws-ebs-csi-driver/blob/master/docs/parameters.md)
- Provisioned initialization rate and FSR are not supported for EBS volume copies. — [AWS docs: EBS FSR](https://docs.aws.amazon.com/ebs/latest/userguide/ebs-fast-snapshot-restore.html) (per search summary)
- OpenEBS ZFS LocalPV supports snapshots and clones. Percona recommends it when you want "volume snapshots and cloning" with good performance. **[older, 2020]** — [pkg.go.dev zfs-localpv](https://pkg.go.dev/github.com/openebs/zfs-localpv@v1.1.0); [Percona blog](https://www.percona.com/blog/2020/11/09/openebs-for-the-management-of-kubernetes-storage-volumes/)
- A practitioner reports running TopoLVM in production with LVM snapshot support. **[2025, anecdotal]** — [r/kubernetes thread](https://redlib.hbubli.cc/r/kubernetes/comments/1jdao89/topolvm_vs_openebs_zfslocalpv_for_databases/miaynkf)
- Longhorn is replicated block storage. Replication adds write overhead and network dependence compared with node-local engines. — [OneUptime: Longhorn vs OpenEBS (2026-03)](https://oneuptime.com/blog/post/2026-03-20-longhorn-vs-openebs/view)
- ZFS LocalPV suits single-node or node-local performance cases, while distributed platforms suit shared or multi-zone storage. — [KubeDojo: Local storage](https://kube-dojo.github.io/on-premises/storage/module-4.3-local-storage/)

### Inferences
- Gotchas for EKS clone mode:
  - Use a StorageClass with `volumeBindingMode: WaitForFirstConsumer` so the restored volume lands in the scheduled pod's AZ.
  - Snapshots are regional, but the new volume is in one AZ. Once created, the pod is pinned to that AZ. If that AZ lacks capacity (common with arm64/Graviton spot), the pod stays Pending.
  - FSR must be enabled in every AZ you might land in, which multiplies cost. FSR is billed per snapshot-AZ-hour, but I did not retrieve the exact 2026 price. That makes it a poor fit for many golden snapshots.
- `volumeInitializationRate` (e.g. 300 MiB/s) is the pragmatic 2026 default for clone mode: a 50 GiB golden DB initializes in about 3 min instead of hours of lazy reads. FSR fits only one hot golden snapshot in one or two AZs.
- For k3s-on-EC2 sandboxes, ZFS LocalPV (or `file_copy_method=clone` on a reflink filesystem) gives sub-second clones on one node with no lazy-load issue. Good fit because k3s sandboxes are single-node anyway.
- Rough ranking for k8scmdr clone mode on EKS: (1) TEMPLATE clone in a shared per-sandbox-pool Postgres, fastest and cheapest; (2) CNPG cluster bootstrapped from an EBS VolumeSnapshot with `volumeInitializationRate`; (3) FSR only if a 1-min p99 matters.

### Gaps
- Could not confirm whether the EBS CSI VolumeSnapshotClass exposes an FSR parameter (e.g. `fastSnapshotRestoreAvailabilityZones`). parameters.md covers only StorageClass. Check `docs/` in the driver repo or the snapshot-related CHANGELOG.
- No measured snapshot → PVC-bound time for the EBS CSI driver found (creation is typically fast; initialization is the cost).
- No measured clone times for ZFS LocalPV, TopoLVM or Longhorn.
- No current FSR pricing retrieved.

## Database operators and Postgres branching (CNPG, Zalando, Crunchy, Neon-likes)

### Takeaway
CloudNativePG is the current default operator. It can bootstrap a new Cluster from a VolumeSnapshot set (`bootstrap.recovery.volumeSnapshots`), and its operand images are multi-arch (amd64 + arm64). Self-hosted Neon-style copy-on-write branching on Kubernetes in 2026 is still alpha or vendor-beta (Peat, Vela, NeonD), so don't build k8scmdr on it.

### Cited Findings
- CNPG recovery supports `bootstrap.recovery.volumeSnapshots` with a `storage` reference to a `snapshot.storage.k8s.io` VolumeSnapshot, plus optional `walStorage`. Docs are current through v1.30.0. — [CloudNativePG 1.28 Recovery](https://cloudnative-pg.io/docs/1.28/recovery); [EDB CNPG v1.30.0 Recovery](https://www.enterprisedb.com/docs/postgres_for_kubernetes/latest/recovery/)
- Snapshots must come from one backup and carry matching `cnpg.io/cluster` / `cnpg.io/backupName` labels. **[older, 1.22]** — [CNPG 1.22 recovery](https://cloudnative-pg.io/documentation/1.22/recovery/)
- Recovery always bootstraps a new cluster; it is never in-place. — [CNPG 1.28 Recovery](https://cloudnative-pg.io/docs/1.28/recovery)
- By default, VolumeSnapshots created by CNPG are retained after their Backup or Cluster is deleted. — [CNPG volume snapshot appendix](https://cloudnative-pg.io/docs/devel/appendixes/backup_volumesnapshot)
- The Barman Cloud plugin is the external backup/recovery path (plugins experimental since 1.25) and can be combined with snapshot recovery. — [CNPG 1.26 recovery](https://cloudnative-pg.io/docs/1.26/recovery); [EDB v1.30.0](https://www.enterprisedb.com/docs/postgres_for_kubernetes/latest/recovery/)
- `cloudnative-pg/postgres-containers` images are multi-arch (linux/amd64, linux/arm64). — [GitHub postgres-containers](https://github.com/cloudnative-pg/postgres-containers)
- CNPG 1.29.0 has been released, and the 1.28.x EOL was set for 2026-06-30. 1.28.3 shipped 2026-05-08. — [PostgreSQL news: CNPG 1.29.0](https://www.postgresql.org/about/news/cloudnativepg-1290-released-3266); [CNPG 1.28 release notes](https://cloudnative-pg.io/docs/1.30/release_notes/v1.28)
- Neon branches are copy-on-write and instant. Reproducing them on Kubernetes usually means restoring a backup or cloning a volume per preview. — [Qovery blog](https://www.qovery.com/blog/migrate-neon-planetscale-to-self-managed-database-kubernetes)
- Peat is a Neon fork that adds a Kubernetes operator, described as alpha. — [Peat README](https://raw.githubusercontent.com/Zabaca/peat/main/README.md); [remio.ai write-up](https://www.remio.ai/post/peat-postgres-fork-adds-kubernetes-management)
- Simplyblock Vela offers Git-style Postgres branching and is self-hostable on Kubernetes, in beta (vendor material). — [Blocks & Files 2026-02](https://www.blocksandfiles.com/block/2026/02/10/simplyblock-provides-postgres-git-style-branching/4090455); [Vela vs Neon (vendor)](https://vela.simplyblock.io/neon-alternative)
- NeonD is an open-source, self-hosted Postgres control plane inspired by Neon (single-author project). — [DEV: NeonD](https://dev.to/matisiekpl/i-built-a-self-hosted-postgresql-control-plane-that-runs-on-single-docker-container-30gm)
- Neon's own reference pattern for preview environments with Kubernetes + Argo CD uses hosted Neon branches. — [Neon blog](https://neon.tech/blog/preview-environments-neon-kubernetes-argo-cd)
- Neon's FAQ lists Neon, Supabase and Xata as supporting Git-style branching. — [Neon FAQ](https://neon.com/faqs/postgres-platforms-database-branching-git)

### Inferences
- For k8scmdr, CNPG gives a uniform shape across all three modes:
  - **seed:** `bootstrap.initdb` + a migration Job.
  - **clone:** `bootstrap.recovery.volumeSnapshots` pointing at a golden snapshot, or a shared CNPG instance + TEMPLATE.
  - **shared read-only:** a CNPG `managed.roles` read-only role on the shared cluster, or a plain `GRANT`.
- Retained CNPG VolumeSnapshots are a prime orphan source: the reaper must delete them explicitly.
- Hosted Neon (a SaaS branch per sandbox) remains the low-effort CoW option if leaving the cluster is acceptable. That is out of scope for "in-cluster".

### Gaps
- Did not research the current status of the Zalando or Crunchy (PGO v5) operators, or arm64 support for them, in 2026.
- Xata's open-source / self-host status and storage mechanism were not confirmed.
- Did not confirm whether Neon storage (pageserver/safekeeper) has an official Helm chart for self-hosting in 2026.

## Redis, Kafka, SQS, S3 isolation per sandbox

### Takeaway
Prefixing (Redis key prefix, Kafka topic + consumer-group prefix, S3 bucket prefix) on shared infra is the common cheap path. Per-sandbox in-namespace instances are cheap for Redis. Licensing changed for the usual local emulators: LocalStack Community was archived in March 2026 and now needs an auth token, and MinIO CE is source-only or maintenance mode. For in-cluster S3, plan on SeaweedFS, Garage or RustFS, or real S3 prefixes.

### Cited Findings
- Previews may use dedicated Kafka topic prefixes and consumer-group isolation. — [Bunnyshell guide](https://www.bunnyshell.com/guides/preview-environments-for-microservices/)
- Alternative: routing-key headers on shared topics or queues, with only the PR's consumers processing them (works for Kafka, RabbitMQ, SQS, Pub/Sub). Per-environment topics push cost into topic-lifecycle automation. — [Signadot preview environments](https://www.signadot.com/solutions/preview-environments/); [Encore: preview environments for microservices (2026-11)](https://encore.dev/articles/preview-environments-for-microservices)
- mirrord supports queue splitting for SQS, Kafka and RabbitMQ. — [mirrord Preview Environments](https://metalbear.com/mirrord/preview-environments/)
- Laravel Cloud injects `REDIS_PREFIX` per preview; other frameworks must configure their Redis client to use it. — [Laravel Cloud docs](https://laravel.com/cloud/docs/preview-environments)
- Namespace-per-PR is the typical isolation boundary, with vcluster for stronger isolation. — [InstaDevOps on DEV](https://dev.to/instadevops/ephemeral-preview-environments-per-pr-environments-tooling-and-cost-control-1b01)
- LocalStack moved to a single image that requires an auth token from 2026-03-23. The Community GitHub repo was archived that day, with no backports for older versions. — [LocalStack blog: Road ahead](https://blog.localstack.cloud/the-road-ahead-for-localstack/); [LocalStack blog: single image](https://blog.localstack.cloud/localstack-single-image-next-steps/)
- Community forks and alternatives: LocalEmu (a fork of the archived Community code) and Floci (described as very new). — [DEV: LocalEmu](https://dev.to/tarekcheikh/meet-localemu-the-free-successor-to-localstack-1hna); [Encore: LocalStack alternatives (2026-10)](https://encore.dev/articles/localstack-alternatives)
- Sources disagree on when the LocalStack bypass variable stopped working (around 2026-04-06). — [DEV: LocalStack broke your pipeline](https://dev.to/peytongreen_dev/localstack-broke-your-testcontainers-pipeline-heres-every-fix-path-1mdk)
- MinIO CE stopped publishing images and binaries (around Oct 2025), declared maintenance mode on 2025-12-03 with source-only distribution, and was reportedly archived in Feb 2026. — [InfoQ 2025-12](https://www.infoq.com/news/2025/12/minio-s3-api-alternatives); [glukhov.org: MinIO CE in 2026](https://glukhov.org/data-infrastructure/object-storage/minio-dead/)
- Alternatives: SeaweedFS (Apache-2.0, closest drop-in), Garage (AGPLv3, lightweight; versioning was missing at one point), RustFS (Apache-2.0). Open edX chose Garage. — [Elestio](https://blog.elest.io/minio-is-in-maintenance-mode-your-guide-to-s3-compatible-storage-alternatives/); [Open edX discuss](https://discuss.openedx.org/t/replacing-minio-in-tutor-minio-why-we-chose-garage-and-what-comes-next/18868)

### Inferences
- Suggested defaults for k8scmdr:
  - **Redis:** a per-sandbox Redis pod (tiny, starts in seconds, dies with the namespace), so there are no prefix bugs.
  - **Kafka:** shared cluster with `sbx-<id>.` topic and consumer-group prefixes, plus ACLs. The reaper must delete topics by prefix, since namespace deletion doesn't touch them.
  - **SQS:** real SQS queues named `sbx-<id>-*`, tagged with owner/TTL, deleted by the reaper. An emulator now carries licensing friction.
  - **S3:** a real bucket with a per-sandbox prefix and a lifecycle rule that expires objects by tag or prefix, or per-sandbox SeaweedFS/Garage.
- Anything outside the namespace (topics, queues, buckets, IAM roles) is the orphan risk. Every external resource needs a `k8scmdr/sandbox=<id>` tag so the reaper can sweep by tag.

### Gaps
- No sources found on Kafka topic-count limits, or on per-sandbox Strimzi clusters vs prefixes in 2026.
- arm64 image availability of SeaweedFS, Garage and LocalEmu not verified.

## Seeding via Helm hooks

### Takeaway
Hooks work for migrations and fixtures but are a weak substrate. Hook Jobs block the client, a failed hook fails the release, and hook resources are not part of the release (uninstall won't remove them). Use `before-hook-creation,hook-succeeded` plus a Job `ttlSecondsAfterFinished`. Remember that `pre-install` runs before the chart's own ConfigMaps and Secrets exist.

### Cited Findings
- Docs are Helm 4.3.1. Helm waits for each hook to be Ready; for Job and Pod hooks that means run to completion. Hooks are blocking. With `--wait`, post-install hooks don't run until release resources are ready. — [Helm docs: Chart Hooks](https://helm.sh/docs/topics/charts_hooks)
- If a hook fails, the release fails. — [Helm docs](https://helm.sh/docs/topics/charts_hooks)
- Hooks run in order of `helm.sh/hook-weight` (string, ascending), then kind, then name. — [Helm docs](https://helm.sh/docs/topics/charts_hooks)
- "Hook resources are not tracked or managed as part of the release"; `helm uninstall` won't remove them, so use a delete policy or a Job TTL. — [Helm docs](https://helm.sh/docs/topics/charts_hooks)
- Delete policies are `before-hook-creation` (the default when none is set), `hook-succeeded` and `hook-failed`, comma-separated. — [Helm docs](https://helm.sh/docs/topics/charts_hooks)
- A user report says failed hook Jobs persisted and caused "job already exists" on redeploy, contradicting the documented default. **[older, Helm 3 era]** — [helm/helm#8694](https://github.com/helm/helm/issues/8694)
- GitLab's chart added `before-hook-creation` so users can reinstall after a failed pre-hook without manual cleanup. **[older]** — [GitLab MR 550](https://gitlab.com/gitlab-org/charts/gitlab/-/merge_requests/550)
- pre-install and pre-upgrade hooks run before the chart's ConfigMaps exist. A workaround is to put the config in a hook with a lower weight. — [helm/helm#8694](https://github.com/helm/helm/issues/8694)
- The common annotation typo `helm.sh/hook-deletion-policy` silently does nothing; the correct key is `hook-delete-policy`. — [KodeKloud chart-hooks article](https://kodekloud.com/blog/chart-hooks/)

### Inferences
- Recommended pattern:
  - Run migrations as a `pre-install,pre-upgrade` Job, with the DB secret in a lower-weight hook or created by k8scmdr beforehand.
  - Run fixtures as a `post-install` Job.
  - Annotate both `before-hook-creation,hook-succeeded` (keep failed Jobs for logs).
  - Set `ttlSecondsAfterFinished`, `backoffLimit: 1-2` and `activeDeadlineSeconds` below the Helm `--timeout`.
  - Have the TUI stream Job pod logs on failure.
- Alternative that k8scmdr controls better: run the seed/clone step itself as an explicit Job before `helm install`, and drop hooks. That gives per-step progress in Bubble Tea and avoids the release becoming `failed` on a fixture bug.
- For clone mode the hook becomes a "wait for DB ready + run pending migrations on top of the golden" step.

### Gaps
- Did not confirm Helm 4 specifics on `--timeout` scope (per-hook vs whole operation) or kstatus-based waiting changes for hooks.

## Cleanup: TTL controllers, stuck namespaces and orphaned cloud resources

### Takeaway
kube-janitor works but is effectively unmaintained (last release v23.7.0, July 2023). Kyverno's classic CleanupPolicy is marked deprecated in Kyverno 1.18 in favour of the CEL-based DeletingPolicy. The `cleanup.kyverno.io/ttl` label still offers a no-code per-resource TTL. Namespace deletion leaves orphans outside the namespace (retained PVs/EBS volumes, CNPG VolumeSnapshots, LBs/SGs when finalizers are force-removed, Kafka topics, SQS queues), so k8scmdr still needs its own reaper that sweeps by tag.

### Cited Findings
- kube-janitor (hjacobs, now on Codeberg) is not archived, but the latest release v23.7.0 and last commit are dated 2023-07-01, with 14 open issues and 7 open PRs. — [Codeberg hjacobs/kube-janitor](https://codeberg.org/hjacobs/kube-janitor)
- kube-janitor annotations:
  - `janitor/ttl`: e.g. `7d`, or `forever` to exempt; age counts from creation.
  - `janitor/expires`: an absolute timestamp.
  - A `--rules-file` takes JMESPath rules; an example rule deletes unused PVCs after 4 days.
  - The example deployment ships with `--dry-run`.
  - Deletion timing depends on the cleanup interval.
  
  — [Codeberg kube-janitor](https://codeberg.org/hjacobs/kube-janitor)
- Kyverno Cleanup Policy page: "FEATURE STATE: Deprecated • Kyverno v1.18". DeletingPolicy is listed as a separate (CEL) policy type, with a "Migrating to CEL Policies" guide. — [Kyverno 1.18 Cleanup Policy](https://release-1-18-0.kyverno.io/docs/policy-types/cleanup-policy/); [Kyverno CEL cleanup policy](https://main.kyverno.io/docs/policy-types/cel-policies/cleanup-policy)
- Kyverno ClusterCleanupPolicy and CleanupPolicy:
  - Use `match`/`exclude`, optional `conditions` on `target.*`, and a cron `schedule`.
  - `deletionPropagationPolicy` accepts Foreground, Background or Orphan.
  - The cleanup controller needs explicit RBAC (get/list/watch/delete) per kind, and Kyverno validates this at install.
  
  — [Kyverno 1.18 Cleanup Policy](https://release-1-18-0.kyverno.io/docs/policy-types/cleanup-policy/)
- The `cleanup.kyverno.io/ttl` label accepts an ISO 8601 absolute time or a duration (`5m`, `4h`, `1d`) relative to when Kyverno observes it. It "can be assigned to any resource". It is reconciled every `ttlReconciliationInterval` (default 1m), and `cleanup.kyverno.io/propagation-policy` is the matching annotation. — [Kyverno 1.18 Cleanup Policy](https://release-1-18-0.kyverno.io/docs/policy-types/cleanup-policy/)
- Common EKS causes of namespaces stuck in Terminating:
  - Ingress with the AWS LB Controller finalizer `ingress.k8s.aws/resources`.
  - TargetGroupBinding resources.
  - Leftover namespace finalizers.
  - After force-clearing finalizers, manually delete the ALB and security groups.
  
  — [DEV: Fixing a stuck Terminating namespace on EKS](https://dev.to/jajera/fixing-a-stuck-terminating-namespace-on-eks-2adm)
- If the controller pods can't run (e.g. CNI removed), finalizers never clear. — [eksctl #7548](https://www.github.com/eksctl-io/eksctl/issues/7548)
- Service type=LoadBalancer uses the `service.kubernetes.io/load-balancer-cleanup` finalizer. — [PTC codeBeamer troubleshooting](https://support.ptc.com/help/codebeamer_ai/en/codebeamer/install_guide/ig_chd_uninstall_troubleshooting.html)
- AWS documents removing namespace finalizers via edit or the `/finalize` API as a last resort. — [AWS re:Post: EKS terminated namespaces](https://www.repost.aws/knowledge-center/eks-terminated-namespaces); [AWS re:Post: stuck pods/namespaces](https://repost.aws/knowledge-center/eks-troubleshoot-stuck-pods-namespaces)
- When deleting EKS clusters, AWS's guidance is to delete LB-type Services and Ingresses first so the controller can remove cloud LBs. — [AWS re:Post: EKS delete cluster resources](https://repost.aws/knowledge-center/eks-delete-cluster-resources)
- CNPG VolumeSnapshots are retained by default after Cluster deletion. — [CNPG volume snapshot appendix](https://cloudnative-pg.io/docs/devel/appendixes/backup_volumesnapshot)

### Inferences
- Reaper design implied by the above:
  1. Stamp the namespace with labels `k8scmdr/owner`, `k8scmdr/sandbox`, `k8scmdr/expires-at` (RFC3339), and optionally `cleanup.kyverno.io/ttl` as a belt-and-braces backstop.
  2. The reaper is a CronJob or a small controller in Go, reusing the k8scmdr libs. It runs an ordered teardown:
     - Delete LB Services and Ingresses first, then wait for finalizers so the controller removes ALB/NLB/SGs.
     - Delete CNPG Clusters and the VolumeSnapshots it labelled.
     - Run `helm uninstall`, then delete leftover hook Jobs.
     - Delete the namespace.
     - Sweep external resources (EBS volumes in `available` state, EBS snapshots, SQS, Kafka topics, S3 prefixes, IAM) by tag `k8scmdr/sandbox`.
  3. Alert on namespaces still Terminating after N minutes. Never auto-strip finalizers, since that is what creates orphans.
- StorageClasses for sandboxes should use `reclaimPolicy: Delete`. The EBS CSI driver tags volumes with the PVC namespace/name (`kubernetes.io/created-for/pvc/namespace`, from training knowledge, verify), so the reaper can sweep `available` volumes whose namespace no longer exists.
- Prefer Kyverno over kube-janitor if Kyverno is already in the cluster. Use the TTL label or a CEL DeletingPolicy, since classic CleanupPolicy is deprecated. Otherwise, the k8scmdr reaper alone is simpler than adopting an unmaintained Python controller.

### Gaps
- Did not retrieve the DeletingPolicy schema or GA status in Kyverno 1.18/1.19.
- No source found that specifically documents EBS CSI orphaned volumes with `reclaimPolicy: Retain`, or with PVs whose deletion fails because the volume is still attached.
- Did not survey other TTL controllers (e.g. Okteto/Bunnyshell/Signadot built-in TTLs, `kube-cleanup-operator`, or vcluster sleep/delete) in depth.
