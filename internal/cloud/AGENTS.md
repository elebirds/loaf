# Cloud operation rules

Apply these rules to Resources, provider adapters, credentials and prompts.
See the [cloud guide](../../manual/en/cloud.md) for commands. Use simulated
providers and prompt tests. Real stock, account or billing checks need explicit
authorization.

## Choose within the approved plan

- Flags and `cloud acquire -i` fill one typed request. Skip choices already
  supplied by flags or profiles. Prompts and concise stderr progress belong
  in CLI code. Matching, validation and budget decisions belong in the domain.
  Acquisition with `--yes`, `--dry-run`, `--json` or a non-TTY never prompts.
- Acquisition preview stays offline and read-only. Do not access credentials,
  call a provider, allocate IDs or write state. A real invocation stays in
  the foreground, needs approval and can rent at most one instance. Leave
  training, shutdown and destruction to separately authorized actions.
- Enforce every hard condition. Unknown hardware cannot satisfy a minimum.
  Memory is per GPU. Use exact decimal CNY quotes for whole-instance hourly
  compute and a separate daily disk cap. Rank by pool tier then price. Filter
  before quoting the top candidates concurrently. Never substitute a fixed offer.

## Preserve identity and billing facts

- Keep account, authentication, product and instance distinct. Use the selected
  credential store and API. Never substitute another store, product or auth
  backend. Resolve existing receipts and runs with their saved identities even
  after defaults change or an alias is rebound. Keep secrets out of TOML and
  output. Bound HTTP responses, verify TLS and restrict redirects. Preserve
  provider error codes and messages verbatim in local results and receipts.
  Keep response bodies, headers and unrelated fields out of diagnostics.
  Send only Loaf's error classification to webhooks.
- Persist intent before paid or destructive mutations. Requote the selected
  offer just before creation without rescanning the inventory. Only confirmed
  no-stock rejection permits another allocation attempt within the plan.
  A read retry must never replay a mutation.
  Keep ambiguous requests and block duplicate purchases. On readiness failure
  return the original instance, request and `cloud bind --request` continuation.
- A clone retains source principal, region, image and disk constraints and
  inherits GPU model and count unless overridden. Never fall back to ordinary
  creation. Wait up to the requested readiness bound (maximum 2h), checking
  for stalls. Rebind only the selected alias with `--replace`. Release the
  source only with `--release-source` after copy and SSH readiness succeed.

## Respect provider differences

- AutoDL polls with jitter and backoff from 2s by default, minimum 1s. After
  HTTP 401 or `TokenExpired`, session auth may refresh from a saved password
  digest and update the selected store. Stop on `AUTH_CHALLENGE_REQUIRED`.
  Offer supported `--no-gpu` maintenance startup or an explicit clone when
  stock runs out. On first bind prefer writable `/root/autodl-tmp/loaf/projects`
  unless the caller supplied a remote directory.
- Colab keeps `api` (v1beta with quota project) and `tun` separate. Keep
  explicit OAuth or ADC selection. Poll every 60s by default, minimum 30s,
  with fast-503 cooldown and backoff up to 10m. Stop on `ACCOUNT_RESTRICTED`
  (outcome 5), `QUOTA_EXCEEDED`, `TOO_MANY_INSTANCES` (412),
  `PRECONDITION_FAILED` or `QUOTA_PROJECT_DENIED`. Save the v1beta
  `operation_id` for reconciliation. Bind through proxy readiness, omit SSH
  export and keep keepalive foreground-only with a deadline.
