# Cloud acquisition contracts

These rules also apply to Resources workflows, AutoDL adapters and credential
changes. See the public cloud guide and provider tests for exact request formats.

- Flags and `cloud acquire -i` build the same typed application input. Interactive
  acquisition uses thin inline `huh` prompts (`internal/cli/prompt` +
  `internal/cli/cloud_acquire.go`) and concise stderr progress lines
  (`internal/cli/cloud_render.go`), skipping steps already supplied by flags or
  profiles; cloud/application owns matching, validation and budget interpretation.
  Do not add full-screen pages, roadmaps, custom raw-terminal engines or policy
  inside prompt helpers. `--yes`, `--dry-run`, `--json` and non-TTY calls never
  open prompts.
- Match every hard condition; unknown hardware cannot satisfy a minimum. GPU memory
  is per card, compute price covers the requested instance, and expanded storage has
  its own daily cap. Use exact decimal CNY and the adapter's real quote contract.
  Ordered `--pool` tiers (`model<=cap,...`) match by tier priority, then price
  ascending; `Search` filters/ranks before quoting only the Top-K candidates
  concurrently.
- Account, auth mode, compute product and frozen instance identity are distinct.
  Current defaults never reinterpret an old receipt or binding. Credentials stay in
  their explicit keyring/file store, never TOML or output; do not silently fall back
  between stores, products or session/developer APIs. On HTTP 401 / `TokenExpired`,
  session adapters may silently reauthenticate using a saved SHA-1 digest and update
  the local credential store, failing immediately on `AUTH_CHALLENGE_REQUIRED`.
- Persist intent before paid or destructive lifecycle mutations (`acquire`,
  `start`, `stop`, `release`). An ambiguous response retains the same
  request/instance and blocks another purchase; only a confirmed no-stock rejection
  permits another allocation within the approved plan. Requote the selected offer
  immediately before creation without redundant full-page rescans; a read retry
  must not replay a mutation. Minimum `poll_interval` is `1s` (default `2s` with
  jitter and backoff).
- Preview (`--dry-run`) is local and read-only: no credentials, provider calls,
  state writes or allocated IDs. Real acquisition authorizes at most one instance
  and requires explicit consent. It never starts training automatically and never
  releases a source or shuts down an instance unless explicitly authorized
  (`--release-source`, `cloud release`, `--auto-stop`, or `--idle-shutdown`).
- Fixed offers (`--offer`) never substitute another card. Clone acquisition
  (`--clone-from`) keeps the source principal/region/image/disk constraints and
  inherits source `gpu_model` and `gpu_count` when not overridden; no fallback to
  ordinary creation. `--replace` updates the alias in place while historical runs
  retain their original bindings; `--release-source` releases the old instance only
  after clone copy and SSH readiness succeed. Clone readiness supports up to 2h
  (`--ready-timeout`) with stall detection.
- `cloud start --no-gpu` boots an instance in no-GPU maintenance mode when supported;
  normal `cloud start` returning `NO_STOCK` suggests `--no-gpu` and in-place
  `--clone-from --replace`. On first AutoDL bind without an explicit `--remote-dir`,
  auto-detect writable `/root/autodl-tmp` for `remote_base = "/root/autodl-tmp/loaf/projects"`.
- A readiness failure ends with the original request/instance and a CLI continuation
  (`cloud bind --request`), not another rental or management menu.
- Keep provider HTTP errors classified and private: bounded responses, normal TLS,
  no redirects to arbitrary token destinations, and no raw secret response bodies.
- Google Colab supports two explicit products (`api` for `colaboratory.googleapis.com/v1beta`
  with GCP `quota_project`, and `tun` for zero-GCP `/tun/m/*` + `v1/user-info`) with
  `oauth2` or `adc` auth; never silently fall back between `api` and `tun`. Enforce a
  `30s` minimum polling interval (default `60s`, backoff up to `10m`, fast-503 cooldown)
  and halt immediately on `ACCOUNT_RESTRICTED` (`outcome=5`), `QUOTA_EXCEEDED`,
  `TOO_MANY_INSTANCES` (`412`), `PRECONDITION_FAILED`, or `QUOTA_PROJECT_DENIED`.
  Persist `v1beta` LRO `operation_id` on receipts for deterministic `reconcile`, bind
  Colab aliases via proxy readiness without SSH export, and keep keep-alive foreground-only
  and deadline-bounded.

Use existing simulated provider and prompt tests for changed behavior. Real stock,
account and billing checks need separate explicit authorization; fixture results
do not establish them. Keep new provider/adapter work driven by actual demand.
