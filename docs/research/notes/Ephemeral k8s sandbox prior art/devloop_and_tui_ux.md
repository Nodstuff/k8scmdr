# Dev-loop tools and terminal UX for Kubernetes (Tilt, Skaffold, DevSpace, k9s, Charm/Bubble Tea, Helm SDK) — as of Dec 2026

Research budget note: ~16 tool calls. Primary sources were preferred. Items marked "(unverified, background knowledge)" in Inferences were not confirmed by a fetched source this session.

## 1. Tilt / Skaffold / DevSpace: status of many resources, logs, errors, build progress; loved/hated; config design that aged badly

### Takeaway
Tilt sets the UX bar: a resource list grouped by labels, two separate statuses per resource (update/build-deploy vs runtime/health), a per-resource manual trigger button, and logs you can filter by source, level and regex. Skaffold and DevSpace are mostly CLI tools with interleaved log streams. On config, Skaffold's many beta schema versions (`v4beta11`→`v4beta13`, with `skaffold fix` and auto-upgrade) and DevSpace's v5→v6 rewrite around shell "pipelines" show how expensive schema churn is. Tilt's Starlark Tiltfile is flexible but brings evaluation and reload problems.

### Cited Findings
- Tilt UI "Resource Overview" groups all resources by their resource labels — [Tilt docs: Tilt UI tutorial](https://docs.tilt.dev/tutorial/3-tilt-ui.html)
- Each Tilt row shows **update status** (build image and apply to cluster) and **runtime status** (pod running and passing readiness) separately — [Tilt docs](https://docs.tilt.dev/tutorial/3-tilt-ui.html); same two-status model described at [devenv-as-code.com](https://devenv-as-code.com/)
- Tilt row controls: copy Pod ID, custom buttons ("widgets") for one-off tasks such as tests or lint, endpoints/port-forward links, and a per-resource toggle to pause/resume auto-update. Manual trigger mode is set in the Tiltfile, and an update can always be triggered on demand with the ↻ "Trigger Update" button — [Tilt docs](https://docs.tilt.dev/tutorial/3-tilt-ui.html)
- Tilt Resource Details puts logs first. An "All Resources" view interleaves logs from every service. Logs filter by source (build/update vs runtime), by level (errors/warnings, with "... (more)" to show surrounding context), and by non-destructive keyword/regex — [Tilt docs](https://docs.tilt.dev/tutorial/3-tilt-ui.html)
- Tilt collects errors/warnings from Docker build failures and Kubernetes events, and the level filter brings them forward — [Tilt docs](https://docs.tilt.dev/tutorial/3-tilt-ui.html)
- Tilt's live_update (syncing files into running containers without an image rebuild) is called its "killer feature" — [grokdevops wiki comparison](https://grokdatum.github.io/grokdevops-wiki/library/comparisons/developer-experience/local-dev) (opinionated, unsourced wiki)
- Tilt docs carry a banner "Tilt is joining Docker", which may affect future direction — [docs.tilt.dev/skaffold](https://docs.tilt.dev/skaffold)
- Tiltfile/Starlark pain points from issue trackers:
  - a host command inside `workload_to_resource_function` fails with an internal "start tiltfile not found" error, and with `local_resource` Tilt itself crashes — [tilt-dev/tilt#6349](https://github.com/tilt-dev/tilt/issues/6349)
  - a project built on Tilt reports: Tilt stops watching files after it rejects the resource graph — [flisk#2701](https://github.com/flisk-sh/flisk/issues/2701)
  - the same project reports newly enabled resources stuck Disabled after a reload — [flisk PR#2771](https://github.com/flisk-sh/flisk/pull/2771)
  - the same project reports the Tiltfile evaluated three times per start, with a 46.8 s reload — [flisk#4128](https://github.com/flisk-sh/flisk/issues/4128)
  - the flisk items come from one downstream project, not Tilt in general
- A Tiltfile with logic but no resources prints "No resources found". Tilt's position is that "Starlark is the flexible medium through which you describe what to run and build" — [Tilt blog, 2022](https://blog.tilt.dev/2022/04/12/a-dev-environment-repl.html)
- Skaffold "lacks a UI", which limits it to technically adept users (2021 article, older) — [vcluster/Loft: Skaffold vs Tilt vs DevSpace](https://website.vcluster.com/blog/skaffold-vs-tilt-vs-devspace); [dev.to mirror](https://dev.to/loft/skaffold-vs-tilt-vs-devspace-1k77)
- Skaffold leans toward CI/CD integration and integrates with Cloud Code IDE extensions. DevSpace positions itself for remote development against shared clusters and has a smaller community than Tilt or Skaffold — [grokdevops wiki](https://grokdatum.github.io/grokdevops-wiki/library/comparisons/developer-experience/local-dev) (opinionated)
- Skaffold config schema churn:
  - `skaffold fix` upgrades an older skaffold.yaml schema to a newer one — [Skaffold CLI reference](https://skaffold.dev/docs/references/cli/); [Upgrading v1→v2](https://skaffold.dev/docs/upgrading/)
  - the binary auto-upgrades older configs "as best as it can" — [Skaffold deprecation policy](https://skaffold.dev/docs/references/deprecation/)
  - v2.12.0 (May 2024) introduced schema `v4beta11`, and a later PR discusses `v4beta13` — [Skaffold releases](https://github-redirect.dependabot.com/GoogleContainerTools/skaffold/releases/latest); [PR #9690](https://github.winford.workers.dev/GoogleContainerTools/skaffold/pull/9690)
- Skaffold added parallel Helm deploys with goroutines/errgroup behind a concurrency config option. Sequential install stays the default — [Skaffold PR #9451](https://github.com/GoogleContainerTools/skaffold/pull/9451)
- DevSpace v6 config (`devspace.yaml`):
  - top level: `version`, `name`, `imports`, `functions`, `pipelines`, `images`, `deployments`, `dev`, `vars`, `commands`, `dependencies`, `pullSecrets`, `localRegistry`, `require` — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)
  - `name` must be unique per namespace: DevSpace won't run two active projects with the same name in one namespace. Defaults to the directory name — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)
  - older config versions are auto-converted to the latest — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)
  - `hooks` are deprecated in favour of `pipelines` (POSIX-shell-like scripts that override the built-in `dev`/`deploy`/`build`/`purge` behaviour) — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)
  - `vars` can come from a static value, an interactive prompt (default, options, validation, password masking), a command's output, or an environment variable — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)
  - Helm deployments take chart source (repo/git/local), values plus value files, and upgrade/template args. The `dev.*` section targets a pod by image or label selector and configures sync, ports (forward and reverse), a terminal (only one per pipeline), log streaming with a tail length, attach, and SSH — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)
  - `dependencies` are full standalone projects. `imports` merge config fragments — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)

### Inferences
- **Copy Tilt's two-status column** in k8scmdr's resource table: `DEPLOY` (helm pending/installing/failed/deployed, with duration) and `RUNTIME` (pods ready x/y, CrashLoop, ImagePullBackOff). Users can then tell "my deploy failed" from "my app is crashing".
- **Copy the manual trigger model.** k8scmdr v1's explicit deploy keypress maps to Tilt's manual trigger mode plus the ↻ button. Offer per-service deploy (`d` on a row) and deploy-all (`D`).
- **Logs:** an "All" view with service-name prefixes, plus per-service views. Filter by source (`helm`/`events` vs `pod`), by level (errors-only toggle that shows context lines), and by regex. Surface Kubernetes Events (FailedScheduling, ImagePullBackOff) as first-class error lines. Tilt's best value is that it turns events into visible errors.
- **Config lessons:**
  - Avoid a Turing-complete config. Tilt's Starlark pain and DevSpace's shell pipelines both push logic into the config.
  - A declarative YAML with a `kind` is the right call for something an operator/PR bot must reconcile.
  - Budget for schema evolution up front (`k8scmdr fix`/convert, auto-upgrade on read). Skaffold's long `v4betaN` tail shows the cost of many beta bumps.
  - Use DevSpace's per-namespace unique `name` rule as the sandbox identity/locking rule.
- DevSpace's `vars` with an interactive prompt map naturally onto a Huh form inside the TUI: prompt for missing values, then write them back into the YAML.

### Gaps
- No primary HN/Reddit "love/hate" threads were fetched. Sentiment rests on vendor-adjacent comparisons (Loft/vcluster sells DevSpace; Tilt docs frame Tilt as an upgrade from Skaffold) and one opinionated wiki.
- Not verified: the status of Tilt after "joining Docker" (maintenance cadence in 2026), Tilt's terminal HUD mode, and Tilt snapshots.
- Not verified: Skaffold's latest schema version as of late 2026, and how Skaffold's `dev` output presents build progress and status checks (`statusCheck` deadline).

## 2. k9s: navigation, keybindings, views worth copying; many contexts/clusters

### Takeaway
k9s's vocabulary is now what Kubernetes TUI users expect, so copy it rather than invent new keys:

| Key | Action |
|---|---|
| `:` | command mode with resource aliases |
| `/` | filter (`/!` inverse, `/-l` label selector, `/-f` fuzzy) |
| `?` | help |
| `esc` | back |
| `ctrl-a` | list aliases |
| `[` `]` `-` | command history |

k9s keeps config per cluster and per context (read-only, skin, favourite namespaces, hotkeys, plugins). That is the model for handling many contexts safely.

### Cited Findings
- All findings below come from the [k9s README (derailed/k9s master)](https://cdn.jsdelivr.net/gh/derailed/k9s@master/README.md).
- **Keys:**
  - `?` shows help, including custom hotkeys
  - `ctrl-a` lists aliases
  - `esc` goes back and also leaves command/filter mode
  - `:q` or `ctrl-c` quits (`noExitOnCtrlC` disables `ctrl-c`)
  - `space` marks a row, `ctrl-space` marks a range, `ctrl-\` clears marks
  - `ctrl-d` deletes with a TAB/ENTER confirm, `ctrl-k` kills without confirming
- **Filters:** `/regex`, `/! regex` (inverse), `/-l label-selector`, `/-f fuzzy`.
- **Command mode:**
  - `:pod`, `:pod ns-x`, `:pod /fred`, `:pod app=fred,env=dev`
  - `:pod @ctx1` switches context inline. `:ctx` / `:ctx name` switches context, `:ns` switches namespace
  - `-` returns to the last command, `[`/`]` move through command history
  - other views: `:xray`, `:pulses`, `:popeye`
- **Read-only mode:** `--readonly` flag or `readOnly` in config, settable per cluster/context. It disables edit (`e`) and plugins marked `dangerous: true`.
- **Per-cluster/context config:** `$XDG_DATA_HOME/k9s/clusters/<cluster>/<context>/config.yaml` with `skin`, `logo`, `readOnly`, `namespace.active`, `namespace.favorites`, `lockFavorites`, `view.active`, `featureGates`. `K9S_SKIN` env var also sets the skin.
- **Logs view (`k9s.logger`):**

  | Setting | Default | Notes |
  |---|---|---|
  | `tail` | 100 | |
  | `buffer` | 1000 | lines kept |
  | `sinceSeconds` | -1 | |
  | `showTime` | false | toggle `t` |
  | `textWrap` | false | toggle `w` |
  | `disableAutoscroll` | — | |
  | `columnLock` | — | |
  | `logBufferSize` | 50 | channel size; raise if lines drop under high throughput |

- **Hotkeys:** global `hotkeys.yaml` plus per-context files. Fields are `shortCut`, `description`, `command`, `override`, `keepHistory`. Hotkeys reload automatically and appear in `?`.
- **Plugins:** fields `shortCut`, `scopes`, `command`, `args`, `background`, `confirm`, `dangerous`, `overwriteOutput`, plus up to 5 typed `inputs` (string/number/bool/dropdown). Env vars available: `$NAME`, `$NAMESPACE`, `$CONTEXT`, `$CLUSTER`, `$FILTER`, `$CONTAINER`, `$KUBECONFIG`, `$COL-<COLUMN>`.
- **Port-forward:** `shift-f` on a container creates a forward. The `pf` view lists active forwards, and `ctrl-b` benchmarks one. Port-forwards last only for the k9s session.
- **Refresh:** `refreshRate` defaults to 2.0 s, and lower values are capped at that minimum. `ui.headless` hides the header and `ui.crumbsless` hides the breadcrumbs.

### Inferences
- **Key map for k8scmdr:**
  - `:` command palette (`:sandbox`, `:svc`, `:logs`, `:ctx`), `/` filter with the same `!`/`-l`/`-f` modifiers, `?` help listing every binding, `esc` back
  - `d` deploy, `ctrl-d` destroy sandbox with a typed-name confirm (destroy is far more destructive than k9s pod delete), `l` logs, `shift-f` port-forward, `t`/`w` in logs for time/wrap
  - breadcrumbs (`cluster > sandbox > service > pod`)
- **Context safety:**
  - show the active kube context and AWS account/region prominently in the header
  - allow a per-context skin/colour (for example red header on shared prod-adjacent EKS)
  - per-context `readOnly`
  - never switch context implicitly; require `:ctx` and echo it
- **Port-forwards view:** a `pf`-like view listing active forwards with local URL, owned by the TUI session and torn down on exit (matching k9s semantics). Persisting forwards across sessions would need a background daemon. Defer that.
- **Log buffer:** cap it (k9s default 1000 lines in view) and make the cap configurable. Same lesson for k8scmdr's ring buffer.
- **Refresh:** k9s polls with a 2 s floor. k8scmdr should use informers/watches for sandbox resources rather than polling (see section 3).

### Gaps
- Not verified: k9s pain points from users (memory use on large clusters, many-context performance). No issue threads were fetched.
- Not verified: how k9s internally shares informers across views.

## 3. Engine libraries: client-go vs controller-runtime, Helm v3/v4 SDK embedding, multi-pod log streaming, port-forwarding

### Takeaway
- **Helm:** Helm 4 is GA (Nov 2025), and docs are at 4.3.1 by late 2026. Helm 3 security fixes end 11 Nov 2026, so a new Go tool in Dec 2026 should embed `helm.sh/helm/v4`.
  - Helm 4 brings kstatus-based waiting, server-side apply by default for new installs, slog logging, and `--atomic` renamed to `--rollback-on-failure`.
  - Known SDK gotchas: goroutine leaks when a context is cancelled during Wait, versions that need pinning, and no documented concurrency guarantee for `action.Configuration`.
- **Port-forward:** client-go has websocket port-forward with SPDY fallback. kubectl uses websockets by default since Kubernetes 1.31.

### Cited Findings
- **Helm 4 release and SDK status:**
  - GA in November 2025 for Helm's 10th anniversary — [CNCF announcement](https://www.cncf.io/announcements/2025/11/12/helm-marks-10-years-with-release-of-version-4/); [Helm blog: Helm 4 released](https://helm.sh/blog/helm-4-released)
  - Helm docs version selector shows **4.3.1** as current, with 3.22.1 as the previous major — [helm.sh/docs/sdk](https://helm.sh/docs/sdk)
  - Helm 3 gets bug fixes until **July 8, 2026** and security fixes until **November 11, 2026**, with only k8s client-lib bumps backported — [Helm blog](https://helm.sh/blog/helm-4-released). A DEV article claims Feb 10, 2027 — [dev.to migration guide](https://dev.to/amareswer/helm-4-migration-guide-what-breaks-and-how-to-fix-it-before-eol-4p99); the official blog wins
- **Helm 4 SDK-relevant changes** — [Helm blog](https://helm.sh/blog/helm-4-released):
  - resource watching/waiting reworked on **kstatus**
  - server-side apply support
  - logging moved to **slog**
  - content-based local chart caching and reproducible builds
  - plugin system redesigned (WASM plugins); post-renderers are now plugins
  - SDK supports multiple chart API versions
- **Helm 4 overview** — [Helm 4 overview](https://helm.sh/docs/overview):
  - `--atomic` → `--rollback-on-failure` and `--force` → `--force-replace`; old flags warn
  - new installs default to **server-side apply**, while upgrades/rollbacks keep the release's previous apply method (Helm 3 releases stay client-side apply)
  - Charts v3 is experimental behind `HELM_EXPERIMENTAL_CHART_V3`
  - post-renderers are referenced by plugin name, not executable path
  - "API breaking changes are now complete"
- **Helm 4 import path and churn:**
  - embedders change imports from `helm.sh/helm/v3` to `helm.sh/helm/v4`. Helm commands can be embedded in other apps, and multiple loggers are supported — [InfoQ](https://www.infoq.com/news/2025/11/helm-4) (secondary)
  - pkg.go.dev README still says Go SDK and CLI APIs "are changing" — [pkg.go.dev helm/v4](https://pkg.go.dev/helm.sh/helm/v4)
  - 4.1.x added `LoadArchive` and custom kstatus readers. 4.2.3 notes mention fixing SDK errors by bumping cli-utils, controller-runtime and k8s 1.36.1 — search summary of Helm changelogs via [pkg.go.dev](https://pkg.go.dev/helm.sh/helm/v4) (not directly fetched; treat as secondary)
- **Helm SDK concurrency/cancellation:**
  - `RunWithContext` for Install/Upgrade with Wait/WaitWithJobs/Atomic can leak goroutines when the context is cancelled, because the actions don't wait for the kube client's Wait to finish. The PR proposes context-aware wait methods on the kube client interface — [helm/helm PR #13135](https://github.com/helm/helm/pull/13135). Whether it merged into v4 is not confirmed
  - a third-party architecture write-up says `action.Configuration` holds shared deps and includes a mutex — [panos-zamos Helm architecture notes](https://panos-zamos.github.io/go/docs/projects/helm/architecture/) (unofficial, unverified)
- **Port-forward in client-go:**
  - `tools/portforward` has a websocket tunneling dialer that wraps SPDY over websocket — [client-go tunneling_dialer.go](https://sources.debian.org/src/golang-k8s-client-go/0.32.3-2/tools/portforward/tunneling_dialer.go)
  - a fallback dialer switches to the secondary (SPDY) only when the primary fails with an upgrade failure (`httpstream.IsUpgradeFailure`) — [fallback_dialer_test.go](https://sources.debian.org/src/golang-k8s-client-go/0.32.3-2/tools/portforward/fallback_dialer_test.go); [fallback_dialer.go](https://sources.debian.org/src/golang-k8s-client-go/0.33.4-1/tools/portforward/fallback_dialer.go)
  - since Kubernetes 1.31, kubectl uses WebSockets instead of SPDY by default. The `PortForwardWebsockets` gate was added in 1.30 and is beta/on in 1.31 — [Kubernetes blog: websockets transition](https://kubernetes.io/blog/2024/08/20/websockets-transition)
  - motivation: SPDY has been deprecated since 2015, and many proxies, gateways and load balancers don't support it — [KEP-4006](https://www.kubernetes.dev/resources/keps/4006/)
- **Skaffold's precedent for parallel Helm deploys:** errgroup with a concurrency knob, sequential by default — [Skaffold PR #9451](https://github.com/GoogleContainerTools/skaffold/pull/9451)

### Inferences
- **Helm v4, not v3.** Helm 3 is out of security support as of Nov 2026. Pin an exact minor (v4.3.x) and wrap Helm behind a narrow internal interface (`Install/Upgrade/Uninstall/Status/History`), because the SDK still declares its API as changing.
- **Waiting and rollback:**
  - use Helm 4's kstatus-based wait for readiness instead of hand-rolled polling
  - set the SDK equivalent of `--rollback-on-failure` on upgrades and uninstall-on-failure on first installs. Exact field names in `action.Upgrade`/`action.Install` were not verified; check godoc for v4.3
  - always pass an explicit timeout
  - because of the cancellation goroutine leak (PR #13135), don't treat cancel-mid-wait as free. Let the wait finish or time out, or verify the fix landed in v4
- **Concurrency:** one `action.Configuration` per release/namespace operation (cheap to build), and parallel deploys bounded by an errgroup limit, as Skaffold does. Don't share one Configuration across goroutines without verifying thread safety.
- **Kube client config:** build a `genericclioptions.ConfigFlags` (it implements `RESTClientGetter`) with explicit `Context`, `Namespace` and `KubeConfig`, rather than relying on `HELM_*` env/`cli.New()` defaults. This avoids the "the TUI's context differs from Helm's context" class of bug. (unverified, background knowledge: in v3, `action.Configuration.Init(getter, ns, driver, log)` took a `RESTClientGetter`; v4 replaced the log func with slog.)
- **Logging:** with slog in v4, route Helm's logger into a handler that emits `tea.Msg` (via `p.Send`) or into a per-operation ring buffer. Never let it write to stdout, because it would corrupt the TUI.
- **Dependency weight:** embedding Helm pulls in a large tree (k8s.io/*, oras, containerd bits, cli-utils, controller-runtime per the 4.2.3 notes). That fixes k8scmdr's client-go/apimachinery versions to Helm's. Choose client-go versions to match the pinned Helm.
- **client-go vs controller-runtime** (unverified, background knowledge):
  - the TUI/CLI should use client-go (typed clientset for pods/logs/events, dynamic client for the Sandbox kind, and a `SharedInformerFactory` scoped by namespace/label for live status)
  - controller-runtime is the natural fit for the future operator
  - the Sandbox API types (`api/v1alpha1`) should live in a separate package usable by both, with only apimachinery deps
- **Multi-pod log streaming** (unverified, background knowledge; stern's pattern):
  - watch pods by label selector, and on each pod/container Running start one `GetLogs(...).Stream(ctx)` goroutine with `Follow: true` and `SinceTime`/`TailLines`
  - on stream EOF, reconnect with `SinceTime` = last-seen timestamp (request `Timestamps: true` so you have it)
  - cancel per-pod contexts on pod delete
  - fan into one channel with a bounded buffer and drop-oldest semantics, keeping a counter of dropped lines to display (k9s exposes `logBufferSize` for exactly this)
  - batch lines into one `tea.Msg` per ~50–100 ms rather than one message per line
- **Port-forward:** use `portforward.NewOnAddresses` with a dialer built through the websocket+SPDY fallback, so it works through ALB/proxies and older clusters. Forward to a pod picked from the Service's endpoints (as kubectl does), and re-establish on pod restart.

### Gaps
- Exact Helm v4 Go field names for wait strategy, rollback-on-failure and server-side apply in `action.Install`/`action.Upgrade` were not fetched (Helm Go SDK intro/examples pages not read).
- Not confirmed: whether PR #13135 merged, or the official thread-safety stance for `action.Configuration`.
- Not verified: Helm v4 binary/dependency size numbers.
- No source fetched on stern's or kubetail's implementation, or on controller-runtime vs client-go guidance for CLIs; those items are background knowledge only.

## 4. Bubble Tea (v2): async ops, streaming logs, multi-pane layout, testing, pitfalls

### Takeaway
Bubble Tea, Lip Gloss and Bubbles v2 went stable on **23 Feb 2026** with new `charm.land/...` import paths, `View() tea.View`, a new "Cursed Renderer" and split key/mouse/paste message types. Start k8scmdr on v2; v1 tutorials and snippets mostly won't compile. Core rules:
- never block in `Update`/`View`; do I/O in `tea.Cmd` or goroutines that `p.Send`
- don't assume ordering between async messages
- size panes from measured Lip Gloss dimensions
- recover panics in Cmds yourself
- teatest (experimental) with a fixed color profile for golden tests

### Cited Findings
- v2 stable release:
  - Bubble Tea, Lip Gloss and Bubbles v2 out of beta on 23 Feb 2026, the first breaking release — [Charm blog](https://charm.land/blog/v2/)
  - new "Cursed Renderer" modeled on ncurses, faster especially over SSH. Other additions: richer keyboard support, synchronized rendering, inline images, clipboard over SSH, first-class inline mode — [Charm blog](https://charm.land/blog/v2/)
  - v2 uses terminal mode 2026 (synchronized output) to reduce tearing/flicker — [newreleases v2.0.0 notes](https://newreleases.io/project/github/charmbracelet/bubbletea/release/v2.0.0)
  - Charm ran v2 in its Crush agent before release. Huh v2, Wish v2 and Gum v2 are rebuilt on Bubble Tea v2 — [Charm blog](https://charm.land/blog/v2/); [Huh v2.0.0](https://newreleases.io/project/github/charmbracelet/huh/release/v2.0.0)
- v2 API changes — [Bubble Tea UPGRADE_GUIDE_V2.md](https://github.com/charmbracelet/bubbletea/blob/main/UPGRADE_GUIDE_V2.md):
  - imports `charm.land/bubbletea/v2` and `charm.land/lipgloss/v2`
  - `View() string` → `View() tea.View` (`tea.NewView`, `SetContent`)
  - alt-screen, mouse mode, focus reporting, bracketed paste, window title and cursor are now `tea.View` fields (`AltScreen`, `MouseMode`, `ReportFocus`, `WindowTitle`, `Cursor`) instead of program options/commands
  - `tea.KeyMsg` is an interface: use `tea.KeyPressMsg`/`tea.KeyReleaseMsg` with `Code`, `Text`, `Mod`. `String()` returns `"space"` for the space bar
  - paste arrives as `tea.PasteMsg`, `tea.PasteStartMsg` and `tea.PasteEndMsg`
  - mouse split into `MouseClickMsg`, `MouseReleaseMsg`, `MouseWheelMsg`, `MouseMotionMsg`
  - `tea.Sequentially` → `tea.Sequence`; `tea.WindowSize()` → `tea.RequestWindowSize`
  - `Init() tea.Cmd` and `Update(msg) (tea.Model, tea.Cmd)` shapes kept
- Tips and pitfalls — [leg100: Tips for building Bubble Tea programs](https://leg100.github.io/en/posts/building-bubbletea-programs/):
  - keep `Update()` and `View()` fast. The event loop handles one message at a time, and `View()` runs after every message
  - offload slow work to `tea.Cmd`
  - messages from Cmds and from `Send()` in different goroutines can arrive in any order (user input stays ordered). Use `tea.Sequence` or order-independent design
  - mutate the model only in `Update`. Changing state from outside goroutines causes races and stale views
  - expect `tea.WindowSizeMsg` early. Store width/height and lay out with Lip Gloss `Width()`/`Height()` of rendered parts, not hard-coded subtraction (borders/padding break it)
  - use a tree of models: the root routes messages to the active child, or broadcasts (for example WindowSizeMsg) to all
  - panics inside Cmds are **not** recovered, which leaves the terminal in raw mode (fix with `reset`); an open issue at time of writing
  - debugging: dump every message to a file and `tail -f` it. `watchexec` works for live reload, `air` didn't with TTY apps
  - teatest for E2E: golden files must be regenerated after changes. VHS tapes for demos/screenshots
- teatest:
  - `teatest.WaitFor(t, tm.Output(), cond, WithCheckInterval, WithDuration)` polls output — [teatest pkg.go.dev](https://pkg.go.dev/github.com/charmbracelet/x/exp/teatest); [Charm blog: teatest](https://charm.land/blog/teatest/)
  - `teatest.RequireEqualOutput` compares against `testdata/*.golden` and is refreshed with `-update` — [Carlos Becker: teatest](https://carlosbecker.com/posts/teatest/)
  - lives in experimental `charmbracelet/x/exp` (API may change). Set a fixed color profile for stable CI golden output, and always set a final timeout — [search summary of teatest guides](https://datapointchris.github.io/dotfiles/learnings/go-tui-testing-strategies)

### Inferences
- **Async deploy pattern:** a deploy keypress returns a `tea.Cmd` that starts the Helm operation in a goroutine with a `context.Context` held in the model (so `ctrl-c`/`x` cancels). Progress goes through `p.Send(deployProgressMsg{...})`. Carry an operation ID in every message so out-of-order or stale results (from a superseded deploy) are dropped.
- **Panics:** wrap every Cmd/goroutine in `defer recover()` that converts the panic into an error message. Unrecovered panics there break the terminal.
- **Log volume:** never send one `tea.Msg` per log line.
  - keep a bounded ring buffer per service (for example 5–10k lines) outside the render path
  - send a coalesced "logs appended" tick at ~10–20 Hz
  - render only the visible window of the Bubbles `viewport`, rather than `SetContent` with the whole buffer each frame (unverified, background knowledge: viewport v1 re-split the full content string on SetContent, which is slow for large buffers)
  - pre-style lines once on ingest, not per frame
  - autoscroll only when already at the bottom (k9s exposes `disableAutoscroll`)
- **Layout:** the root model owns the sizes. Panes are sidebar (sandboxes/services with two status columns, as in Tilt) plus main (logs/details), with a header (context/account/sandbox) and footer (Bubbles `help` keymap). On `WindowSizeMsg`, recompute and broadcast child sizes. Handle very small terminals with a "terminal too small" view.
- **Bubbles/Huh:** Bubbles `table`/`list` for resources, `viewport` for logs, `spinner`/`progress` for deploy phases, `textinput` for filter, `help` plus `key.Binding` for discoverable keys (this gives the k9s-style `?` almost free). Huh v2 forms for "new sandbox" wizards whose output is written to the YAML.
- **Testing:** test the model with pure `Update` calls (table-driven) for most logic. Use teatest with a fixed terminal size and color profile for a few golden end-to-end flows. Stub the engine behind an interface so tests don't need a cluster.
- **Logging:** never write to stdout/stderr while the TUI is running (Helm's slog, klog from client-go). Redirect klog and slog to a file (`tea.LogToFile` existed in v1; v2 equivalent unverified).

### Gaps
- Not fetched: Bubbles v2 / Lip Gloss v2 upgrade guides (viewport changes, the new Lip Gloss layout/compositing API), and Huh v2 specifics.
- Not verified: whether the v2 renderer improves high-frequency log redraw throughput; no benchmarks were found.
- Not verified: the official v2 recommendation for panics in Cmds (the leg100 post may predate v2).

## 5. Designing a CRD-shaped config file (v1alpha1, validation, JSON schema, defaults, CLI + operator reuse)

### Takeaway
Define the Sandbox as real Go types with kubebuilder markers from day one (`+required`/`+optional`, `+kubebuilder:default`, Enum/Pattern/Min/Max, CEL `XValidation`). One source then generates the CRD's OpenAPI v3 schema for the future operator and a JSON Schema for editor autocomplete in the CLI. Plan auto-conversion between versions (as Skaffold and DevSpace do) before the first breaking change.

### Cited Findings
- Kubebuilder validation markers — [Kubebuilder book: CRD validation markers](https://book.kubebuilder.io/reference/markers/crd-validation):
  - `+required`/`+optional` are preferred at field level over the package-level `+kubebuilder:validation:Required/Optional`
  - `+kubebuilder:default` takes any value valid for the field, in pruned form, with best-effort validation only until the CRD is submitted to an API server. `+default` takes JSON values only
  - `Enum` (`;`-separated values), `Pattern`, `MinLength`/`MaxLength`
  - `+kubebuilder:validation:XValidation` with `rule` (CEL, `self`), `message`/`messageExpression`, `reason` (`FieldValueInvalid|Forbidden|Required|Duplicate`), `fieldPath`, `optionalOldSelf` (check `oldSelf.hasValue()`)
  - the API server validates against the generated OpenAPI v3 schema, which must be **structural**. Prefer `int32`/`int64` and `resource.Quantity` for decimal-like values
- Skaffold precedent: versioned `apiVersion` schemas, an explicit `skaffold fix` upgrader and best-effort auto-upgrade — [Skaffold CLI](https://skaffold.dev/docs/references/cli/); [deprecation policy](https://skaffold.dev/docs/references/deprecation/)
- DevSpace precedent: `version` field, with older configs auto-converted to the latest; `name` gives per-namespace uniqueness — [DevSpace config reference](https://www.devspace.sh/docs/configuration/reference)

### Inferences
- **Shape:**
  ```yaml
  apiVersion: k8scmdr.<company>.io/v1alpha1
  kind: Sandbox
  metadata: {name, labels: {owner, pr}, annotations}
  spec:
    target: {eks: {...}} | {ec2K3s: {...}}   # one-of, enforced with CEL
    ttl: ...
    services: [{name, chart: {repo|oci|path, version}, values, valuesFiles, imageOverrides, dependsOn}]
  status: {...}   # written only by the reconciler/TUI
  ```
  Keep `spec` purely declarative (no scripts/hooks), the lesson from Tilt's Starlark and DevSpace's shell pipelines.
- **One schema source:** Go types in `api/v1alpha1` → controller-gen produces the CRD YAML → extract `openAPIV3Schema` to JSON Schema (for example with `openapi2jsonschema`-style tooling; unverified tool choice). Publish it so editors get autocomplete via a `# yaml-language-server: $schema=...` modeline.
- **Validation:** the CLI validates locally with the same schema plus the CEL rules (CEL can be evaluated client-side with `k8s.io/apiserver` CEL libs; unverified complexity), so the TUI and operator reject the same files.
- **Defaults:** apply in one Go `Default()` function shared by CLI and operator (mirroring a defaulting webhook). Mirror simple ones into `+kubebuilder:default` markers. Always write fully defaulted files back out of the TUI only on explicit save, so diffs stay readable.
- **Versioning:**
  - start at `v1alpha1`, and implement `k8scmdr convert` (as `skaffold fix` does) before `v1alpha2`
  - when the operator arrives, use hub/spoke conversion (controller-runtime `Hub`/`Convertible`) with the same conversion code the CLI runs offline
  - avoid many beta bumps (the Skaffold `v4betaN` lesson)
- **CLI/operator split:**
  - put CLI-only concerns (which kube context, local port-forward prefs, UI settings) in a separate user config, as k9s does with per-context config, not in the Sandbox spec
  - `status` should never be persisted to the checked-in file
  - `metadata.name` is the sandbox identity and lock (as with DevSpace's unique `name` per namespace)

### Gaps
- Not fetched: Kubernetes API conventions doc (spec/status, conditions), Kubebuilder multi-version/conversion chapter, or a 2026 tool for CRD→JSON Schema extraction. Recommendations there are background knowledge.
