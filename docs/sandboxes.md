# Sandboxes

```sh
k8scmdr up --project myapp --source ~/src/myapp --addon ui   # or: k8scmdr up -f sandbox.yaml
k8scmdr deploy NAME            # rebuild and redeploy as last brought up (--only IMG, --no-build)
k8scmdr ls                     # sandboxes on every cluster: readiness, expiry, the first problem
k8scmdr status NAME            # workloads, pods, URLs, recent warnings
k8scmdr logs NAME [POD] -f     # every pod and container, or those starting with POD
k8scmdr extend NAME --for 72h  # keep it longer than its lifetime
k8scmdr down NAME              # routes, release, images, tenant, namespace and volumes
k8scmdr                        # the TUI
```

`-c CLUSTER` is needed only when this machine knows more than one cluster.
`--name` sets the sandbox's name (default `<user>-<project>`). Without
`--source`, nothing is built and the chart's own images run.

## What `up` does

1. Installs the cluster's gateway, if it has none yet (see
   [clusters.md](clusters.md#gateway)).
2. Creates the namespace `sbx-<name>`, labelled with its sandbox, owner and
   Project.
3. Creates one tenant on the shared services that are in `tenant` mode.
   Each service's details go into the Secret `k8scmdr-<svc>` in the
   namespace.
4. Builds images from the `--source` checkout for linux/arm64 and pushes
   them to `registry.<cluster>.<zone>/<name>/<image>`, tagged with the
   commit (plus a timestamp when the tree is dirty). ko for `ko:` images;
   for Dockerfiles, Docker if its daemon answers, else Apple's `container`.
   `prepare` commands run first, in the checkout.
5. Renders and checks the chart as `render` does, against the cluster's API,
   before anything is applied.
6. Creates the Project's `secrets`, then runs `helm upgrade --install`,
   waiting for its hooks, with `drop` applied as a post-renderer. Then it
   waits for the Deployments and StatefulSets itself, 20 minutes in all. It
   does not use `--wait`, which runs post-install hooks only once the
   workloads are ready: a chart whose pods wait on a post-install migration
   would never come up.

What a deploy generates (`{{ random }}` values, image tags, the spec) is kept
in the Secret `k8scmdr-sandbox` in the namespace, so running `up` or
`deploy` again keeps passwords that volumes already hold.

Only the sandbox's owner or a cluster admin can deploy, extend or delete it;
see [sharing.md](sharing.md#owners-and-admins).

## Lifetimes and the reaper

Every sandbox expires. `up` and `deploy` stamp the namespace with
`k8scmdr.dev/expires-at`: the sandbox's `ttl` (or `up --ttl`, default 24h)
from that deploy, so a sandbox in use stays. The expiry is stamped again
once a deploy is ready, so a slow build does not eat into it. `ls` shows it,
and `k8scmdr extend NAME --for 72h` moves it, as does `e` in the TUI.

The reaper is one pod in `k8scmdr-system`. Every 30 seconds it deletes each
sandbox whose time has passed, the same way `down` does: its HTTPRoutes, its
release (with hooks), its images in the registry, its tenant, then its
namespace and volumes.

The reaper is a small linux/arm64 binary (`cmd/k8scmdr-reaper`) carried
inside k8scmdr. `cluster up` pushes it as a one-layer image to the cluster's
own registry, so it needs no public registry and always matches the k8scmdr
that installed it. Its ClusterRole may read and delete anything, and write
only namespaces, Secrets and pods.

## The TUI

`k8scmdr` with no arguments opens the TUI, which does everything above
without remembering a command:

| Key | |
|---|---|
| `n` | New sandbox: pick a Project from your catalogues, then its name, checkout, add-ons, shared-service modes, cluster, gateway and lifetime. Progress shows as a checklist, then its URL and login. |
| `enter` | Open the sandbox: URLs, login, expiry, workloads, pods, warnings. `tab` switches to its logs. |
| `l` | Its logs, every pod in its own colour. `p` cycles through pods, `f` follows. |
| `d` | Rebuild and redeploy it. |
| `e` | Keep it longer: 2 hours to a week. |
| `x` | Delete it, after you confirm. |
| `o` / `c` | Open its URL; copy its password. |
| `t` | A deploy keeps running if you leave its screen; `t` brings it back. |

The list covers every cluster this machine has a kubeconfig for, with each
sandbox's state, pods, age and expiry. The form suggests the checkout you
last built a Project from. Everything runs through the same code as the CLI.
