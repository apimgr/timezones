# Configuration reference

This reference lists the current defaults from the server configuration
loader and CLI profile initializer. A value shown as `{}` is an empty mapping;
`[]` is an empty list. Values supplied at runtime or generated from the
deployment are marked as dynamic. Server configuration changes are read from
`server.yml`, sorted `server.d/*.yml` drop-ins, `secrets.yml`, and configuration
assets; the loader watches these inputs and reloads settings. The listener,
database, TLS, daemon, and Tor settings identified by AI.md as restart-required
take effect after restart.

## Server files and precedence

The configuration directory contains three layers: `server.yml` is the base,
`server.d/*.yml` are optional overrides loaded in byte-wise filename order,
and `secrets.yml` contains credentials. Each layer overrides earlier values
key by key. Missing, `null`, empty, or invalid values fall through to the
next lower layer; invalid values produce one warning. The server does not
split or move ordinary settings between files. Credentials found in an
ordinary config file are moved to `secrets.yml` at startup.

The old `yaml.d/` directory is renamed to `server.d/` when the latter does not
exist. If both directories exist, `server.d/` wins and `yaml.d/` is ignored
with one warning. A read-only config directory keeps the old directory and
reads it as the drop-in directory.

The precedence from lowest to highest is: built-in defaults, `server.yml`,
`server.d/` drop-ins, `secrets.yml`, every-start environment variables, and
command-line flags. An unset or invalid value in a higher layer leaves the
lower layer's value active. The server never creates files in `server.d/`.

For example, if `server.yml` sets `server.mode: production`,
`server.d/20-mode.yml` sets `server.mode: debug`, and `server.d/90-mode.yml`
sets it to `null`, the effective value is `debug`: null does not replace a
lower layer. Empty strings, lists, and mappings also behave as missing unless
the setting's reference below defines a meaning for an empty value. A wrong
type, out-of-range value, or failed validation is ignored with one warning
naming the file, line, and key, then the next lower layer is used. Invalid
values in files shadowed by an environment variable or command-line flag are
not validated until that override is removed.

### Settings where empty has a defined meaning

These settings treat an explicit empty value as a real override. Other empty
strings, lists, and mappings fall through to the next lower layer.

| Setting | Meaning of an explicit empty value |
|---|---|
| `server.port` | Select an unused port at startup (or port `80` in an application container) |
| `server.token`, generated service tokens, and `server.security.encryption_key` | Generate and persist the secret as described in the Secrets File rules |
| `server.contact.{role}.email` | Apply the role-specific behavior; for example, `general` falls back to the admin address |
| `server.branding.favicon`, `server.branding.logo`, `server.seo.og_image` | Use the embedded image |
| `server.branding.content.footer.body` | Disable the custom branding block at the top of the application footer |
| `server.seo.canonical` | Use the request origin |
| `server.seo.opengraph.site_name` | Use `server.branding.title` |
| `web.ui.accent` | Use the built-in accent color |
| `server.ssl.letsencrypt.domains` | Derive domains from the resolved FQDN and `DOMAIN` values |
| `server.geoip.allow_countries`, `server.geoip.deny_countries` | Apply no country restriction from that list |
| `server.geoip.presets`, `server.geoip.content_restrictions` | Define no presets or content restrictions |
| `server.notifications.email.smtp.host` | Autodetect the local SMTP server |
| `server.update.cli_min_version` | Enforce no minimum CLI version |
| `server.logs.audit.group` | Do not assign a separate group to `audit.log` (system mode only) |
| `server.tor.binary`, `server.i2p.binary` | Autodetect `tor` or `i2pd` on `PATH` |

The server writes generated changes to the file supplying the effective key;
when only a built-in default supplies it, the value goes in `server.yml`.
Credentials always go in `secrets.yml`. A write changes only that key and
preserves the file's other content and comments. If the supplying file is
read-only, the operation reports an error instead of writing to another file.

## Server default inventory

### Terminal output

| Setting | Default | Purpose |
|---|---|---|
| `output.color` | `true` | Allow ANSI color on a capable terminal; `NO_COLOR` and non-TTY output always disable it |
| `output.emoji` | `true` | Allow decorated console output, including startup-banner icons; disabled for non-TTY output, `NO_COLOR`, and `TERM=dumb` |

`TIMEZONES_OUTPUT_EMOJI` overrides `output.emoji` on every start. The setting
does not enable decoration in pipes, files, or service-manager logs.

### Node and logging

| Setting | Default |
|---|---|
| `server.token` | `""` |
| `server.port` | `""` (selected at startup) |
| `server.fqdn` | `""` |
| `server.address` | `[::]` |
| `server.mode` | `production` |
| `server.api_version` | `v1` |
| `server.baseurl` | `/` |
| `server.pidfile` | `true` |
| `server.daemonize` | `false` |
| `server.logs.level` | `info` |
| `server.logs.access.format` | `apache` |

### Database, cache, and TLS

| Setting | Default |
|---|---|
| `server.database.driver` | `sqlite` |
| `server.database.url` | `""` |
| `server.database.token` | `""` |
| `server.database.cache.path` | `{data_dir}/db/cache.db` for a remote libSQL primary |
| `server.database.cache.sync_interval` | `30s` |
| `server.database.cache.max_age` | `1h` |

A remote `libsql` or `turso` primary always uses this local SQLite mirror. It
serves reads and writes during a remote outage, then replays journaled writes
and completes a full resynchronization before returning to the remote primary.
The mirror file is private (`0600`) in a private directory (`0700`); its
application secrets are encrypted with `server.security.encryption_key`.
| `server.cache.type` | `memory` |
| `server.cache.url` | `""` |
| `server.cache.host` / `port` / `username` / `password` / `db` | `localhost` / `6379` / `""` / `""` / `0` |
| `server.cache.tls` / `tls_skip_verify` | `false` / `true` |
| `server.cache.tls_ca` / `tls_cert` / `tls_key` | `""` / `""` / `""` |
| `server.cache.pool_size` / `min_idle` | `10` / `2` |
| `server.cache.timeout` | `5s` |
| `server.cache.prefix` | `{project_name}:` |
| `server.cache.ttl` | `1h` |
| `server.ssl.enabled` | `false` |
| `server.ssl.cert` / `key` | `""` / `""` |
| `server.ssl.min_version` | `TLS1.2` |
| `server.ssl.letsencrypt.enabled` | `false` |
| `server.ssl.letsencrypt.email` | `""` |
| `server.ssl.letsencrypt.challenge` | `http-01` |
| `server.ssl.letsencrypt.staging` | `false` |
| `server.ssl.letsencrypt.dns_provider` | `""` |
| `server.ssl.letsencrypt.dns_credentials` | `{}` |

### Metrics, diagnostics, limits, and HTTP behavior

| Setting | Default |
|---|---|
| `server.metrics.enabled` / `root.enabled` | `true` / `true` |
| `server.metrics.auth.allow_unauthenticated` | `false` |
| `server.metrics.auth.tokens.prometheus` / `grafana` / `loki` | `""` / `""` / `""` |
| `server.metrics.include_system` / `include_runtime` | `true` / `true` |
| `server.metrics.loki.max_entries` / `max_age` | `1000` / `1h` |
| `server.metrics.duration_buckets` | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` |
| `server.metrics.size_buckets` | `[100, 1000, 10000, 100000, 1000000, 10000000]` |
| `server.debug.pprof` / `log_queries` / `log_cache` | `true` / `true` / `true` |
| `server.debug.log_bodies` | `false` |
| `server.debug.max_body_log_size` | `10KB` |
| `server.debug.block_profile_rate` / `mutex_profile_fraction` | `1` / `1` |
| `server.debug.runtime_endpoints` | `true` |
| `server.limits.max_body_size` | `10MB` |
| `server.limits.read_timeout` / `write_timeout` / `idle_timeout` | `30s` / `30s` / `120s` |
| `server.compression.enabled` / `level` | `true` / `5` |
| `server.compression.types` | `[text/html, text/css, text/javascript, application/json, application/xml]` |
| `server.trusted_proxies.additional` | `[]` |
| `server.trusted_proxies.client_ip_header` | `auto` |
| `server.cors.allowed_origins` | `[*]` |
| `server.cors.allow_credentials` / `max_age` | `true` / `86400` |
| `server.healthz.root.enabled` | `false` |
| `server.rate_limit.read.requests` / `window` | `120` / `60` |
| `server.rate_limit.write.requests` / `window` | `10` / `60` |
| `server.rate_limit.health.requests` / `window` | `120` / `60` |
| `server.rate_limit.strict.requests` / `window` | `10` / `900` |
| `server.rate_limit.auth_failures.requests` / `window` | `5` / `900` |
| `server.rate_limit.global_burst` | `240` |
| `server.csrf.enabled` / `secure` / `exempt_paths` | `true` / `auto` / `[]` |
| `server.url_detection.learning` / `min_samples` / `sample_window` | `true` / `3` / `5m` |
| `server.url_detection.log_changes` / `live_reload` | `true` / `true` |

The two bucket settings are lists of numeric histogram boundaries. Rate-limit
window values are seconds. Empty token settings do not create credentials.
The rate limiter is always enabled. Counters are persisted in `server.db` for
the default `memory` cache and for `none`; a configured Valkey or Redis cache
uses its external counter backend. If that backend is unavailable, requests
remain rate limited and cache health becomes degraded. The loader supplies the
blocklist defaults shown above. The allowlist defaults to an empty list;
entries use `{cidr, description}` objects.

### Overlay networks

| Setting | Loader default |
|---|---|
| `server.tor.binary` | `""` (auto-detect `tor`) |
| `server.tor.expose` / `contact_email` | `false` / `""` |
| `server.tor.use_network` | `false` |
| `server.tor.max_circuits` | `32` |
| `server.tor.startup_timeout` / `circuit_timeout` / `bootstrap_timeout` | `60` / `60` / `180` seconds |
| `server.tor.safe_logging` | `true` |
| `server.tor.max_streams_per_circuit` / `close_circuit_on_stream_limit` | `100` / `true` |
| `server.tor.bandwidth_rate` / `bandwidth_burst` / `max_monthly_bandwidth` | `1 MB` / `2 MB` / `100 GB` |
| `server.tor.num_intro_points` / `virtual_port` | `3` / `80` |
| `server.i2p.enabled` / `expose` | `false` / `false` |
| `server.i2p.binary` | `""` (auto-detect `i2pd`) |
| `server.i2p.sam_address` | `127.0.0.1:7656` |
| `server.i2p.virtual_port` | `80` |
| `server.i2p.inbound_length` / `outbound_length` | `3` / `3` |
| `server.i2p.inbound_quantity` / `outbound_quantity` | `5` / `5` |
| `server.i2p.signature_type` | `7` |
| `server.i2p.bootstrap_timeout` | `300` seconds |

I2P's loader default is disabled. At server startup, if no explicit value is
present in configuration, the application changes that default to enabled
inside application containers. `I2P_ENABLED` seeds the setting on first run;
`--i2p` applies at every start. Tor has no enable switch: the hidden
service starts when a Tor binary is found. Both managers start asynchronously;
their status appears in health responses. Exposure flags control whether the
addresses appear in autodiscovery, health, Help, and the shared footer.

### Tracking and privacy

| Setting | Default |
|---|---|
| `server.tracking.type` / `id` / `url` | `""` / `""` / `""` |
| `server.privacy.data.sold` / `stored_on_server` | `false` / `true` |
| `server.privacy.data.sharing[0].condition` / `.when` / `.data` | `analytics` / `Tracking configured (server.tracking.type set) AND user consents` / `Anonymized: page views, browser type, country` |
| `server.privacy.data.sharing[1].condition` / `.when` / `.data` | `email` / `SMTP configured for sending emails` / `Email address, message content` |
| `server.privacy.data.sharing[2].condition` / `.when` / `.data` | `user_initiated` / `User explicitly shares content (social buttons, exports)` / `Whatever user chooses to share` |
| `server.privacy.retention.period` | `""` |
| `server.privacy.retention.export_available` / `deletion_available` | `true` / `true` |
| `server.privacy.consent.show_until_acknowledged` | `true` |
| `server.privacy.consent.message` | `In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold.` |
| `server.privacy.consent.message_if_sold` | `In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy.` |
| `server.privacy.consent.policy.text` / `url` / `version` | `Privacy Policy` / `/server/privacy` / `1` |
| `server.privacy.consent.buttons.decline` / `accept` | `Decline` / `I Agree` |
| `server.privacy.consent.position` | `bottom` |
| `server.privacy.consent.show_preferences` | `true` |
| `server.privacy.consent.preferences_text` | `Manage Preferences` |
| `server.privacy.cookies.essential.enabled` | `true` |
| `server.privacy.cookies.essential.description` | `Required for the site to function. Includes the owner cookie, security tokens (CSRF) and the consent cookie itself. The theme and language preferences are NOT essential: they are the separate consent-controlled category below. These cookies are strictly necessary and cannot be disabled.` |
| `server.privacy.cookies.preferences.enabled` | `true` |
| `server.privacy.cookies.preferences.description` | `Remember your settings such as theme (dark/light), language, and UI preferences. Without it nothing is saved and the defaults apply on each visit.` |
| `server.privacy.cookies.analytics.enabled` | `true` |
| `server.privacy.cookies.analytics.description` | `Help us understand how visitors use our site to improve the experience.` |
| `server.privacy.cookies.analytics.description_suffix_not_sold` | `Analytics data is anonymized and never sold.` |
| `server.privacy.cookies.analytics.description_suffix_sold` | `Analytics data may be shared with third parties.` |
| `server.privacy.third_party.services` | `[]` |

The default `data.sharing` records are: analytics only when tracking is set
and the visitor consents (anonymized page views, browser type, country); email
when SMTP is configured (address and message); and user-initiated sharing
(content the user chooses to share).

### Security, notifications, contact, and language

| Setting | Default |
|---|---|
| `server.security.encryption_key` / `encryption_key_version` | `""` / `0` |
| `server.security.reports.retention_days` | `365` days after a report is closed |
| `server.security.blocklists.enabled` | `true` |
| `server.security.blocklists.auto_update` | `true` |
| `server.security.blocklists.action` | `reject` |
| `server.security.blocklists.reject_message` | `""` |
| `server.security.blocklists.log_blocked` | `true` |
| `server.security.blocklists.extra_sources` | `[]` |
| `server.security.allowlist` | `[]` (list of `{cidr, description}` entries) |
| `server.csrf.enabled` | `true` (set `false` only for deployments without browser forms) |
| `server.csrf.secure` | `auto` (set the CSRF cookie's Secure attribute from the request scheme; accepts `true` or `false`) |
| `server.csrf.exempt_paths` | `[]` (frontend paths only; glob patterns) |
| `web.security.report_url` | GitHub private vulnerability reporting URL |
| `web.security.keyservers` | `[]` publishes nowhere; configure bare host names to publish the PGP public key |
| `web.security.expires` | One year after PGP key generation |
| `web.security.policy` | `""` (built-in coordinated disclosure policy) |
| `server.notifications.email.smtp.host` | `""` |
| `server.notifications.email.smtp.port` | `587` |
| `server.notifications.email.smtp.username` / `password` | `""` / `""` |
| `server.notifications.email.from.name` / `from.email` | `""` / `""` |
| `server.notifications.email.smtp.tls` | `auto` |
| `server.pages.contact.captcha_secret_key` | `""` |
| `server.pages.help.mcp` | Project-specific Markdown for the MCP help page; set it in `server.yml` or any `server.d/` drop-in |
| `server.backup.encryption_password` | `""` (store in `secrets.yml`) |
| `server.backup.retention.max_backups` | `1` daily full backups |
| `server.backup.retention.keep_weekly` / `keep_monthly` / `keep_yearly` | `0` each |
| `server.backup.retention.max_total_size` | `10%` of the backup volume; `0` disables the cap |
| `server.contact.admin.email` | `""` |
| `server.contact.admin.webhooks.telegram` / `discord` / `slack` / `generic` | `""` each |
| `server.contact.security.email` | `security@{fqdn}` |
| `server.contact.security.webhooks.telegram` / `discord` / `slack` / `generic` | `""` each |
| `server.contact.abuse.email` | `""` |
| `server.contact.abuse.webhooks.telegram` / `discord` / `slack` / `generic` | `""` each |
| `server.contact.dpo.name` / `email` | `""` / `""` |
| `server.contact.general.email` | `""` |
| `server.contact.general.webhooks.telegram` / `discord` / `slack` / `generic` | `""` each |
| `server.tokens.cookie_max_age` | `1y` (365 days) |
| `server.tokens.idle_purge_days` | `0` (disabled) |
| `server.tokens.max_linked` | `25` active linked tokens per owner |
| `server.geoip.enabled` | `true` |
| `server.geoip.deny_countries` / `allow_countries` / `presets` | `[]` / `[]` / `{}` |
| `server.notifications.webui.position` | `top-right` |
| `server.notifications.webui.duration` / `warning_duration` | `3` / `5` seconds (`0` means manual dismissal) |
| `server.notifications.database_error.enabled` / `failures` / `repeat` | `true` / `3` / `24h` |
| `server.notifications.disk_low.enabled` / `threshold_percent` / `repeat` | `true` / `85` / `24h` |
| `server.notifications.email.events.startup` / `shutdown` | `false` / `false` |
| `server.notifications.email.events.backup_complete` / `backup_failed` | `false` / `true` |
| `server.notifications.email.events.ssl_expiring` / `ssl_renewed` / `ssl_renewal_failed` | `true` / `false` / `true` |
| `server.notifications.email.events.security_alert` / `scheduler_error` | `true` / `true` |
| `server.notifications.email.events.update_available` / `update_installed` / `update_failed` / `update_staged` | `false` / `true` / `true` / `true` |
| `server.i18n.default_language` | `en` |
| `server.i18n.available_languages` | `[en, es, fr, de, it, ar]` |

### Updates, restore, and import limits

| Setting | Default |
|---|---|
| `server.update.branch` | `stable` (`daily`, `rolling`, `dev`, and `development` normalize to `devel`) |
| `server.update.auto_install` | `false` |
| `server.update.defer_days` | `0` (0–365 days) |
| `server.update.cli_min_version` | `""` (no minimum) |
| `server.restore.max_archive_size` / `max_expanded_size` | `20GB` / `50GB` |
| `server.restore.max_files` / `max_path_length` | `1000000` / `4096` |
| `server.import.max_archive_size` / `max_expanded_size` | `1G` / `4G` |
| `server.import.max_files` / `max_file_size` / `max_ratio` | `10000` / `512M` / `100` |

Restore and import limits accept positive size values and positive integer
counts. GeoIP country lists accept unique uppercase ISO 3166-1 alpha-2 codes;
named presets are empty by default and never apply automatically.

### Scheduled tasks

`server.scheduler.timezone` defaults to `America/New_York`, and
`server.scheduler.catch_up_window` defaults to `1h`. An invalid zone or
duration is replaced with the corresponding default. The scheduler is always
running; individual task `enabled` settings cannot disable mandatory tasks.

| Task setting | Default |
|---|---|
| `server.scheduler.tasks.ssl_renewal.enabled` / `schedule` | `true` / `0 3 * * *` |
| `server.scheduler.tasks.geoip_update.enabled` / `schedule` | `true` / `0 3 * * 0` |
| `server.scheduler.tasks.blocklist_update.enabled` / `schedule` / `retry_on_fail` / `retry_delay` | `true` / `0 4 * * *` / `true` / `1h` |
| `server.scheduler.tasks.security_cleanup.enabled` / `schedule` | `true` / `30 3 * * *` |
| `server.scheduler.tasks.keyserver_retry.enabled` / `schedule` | `true` / `@every 15m` |
| `server.scheduler.tasks.cve_update.enabled` / `schedule` / `retry_on_fail` / `retry_delay` | `true` / `0 5 * * *` / `true` / `1h` |
| `server.scheduler.tasks.update_check.enabled` / `schedule` | `true` / `0 6 * * *` |
| `server.scheduler.tasks.log_rotation.enabled` / `schedule` | `true` / `0 0 * * *` |
| `server.scheduler.tasks.token_cleanup.enabled` / `schedule` | `true` / `@every 15m` |
| `server.scheduler.tasks.ip_block_cleanup.enabled` / `schedule` | `true` / `@every 1m` |
| `server.scheduler.tasks.backup_daily.enabled` / `schedule` | `true` / `0 2 * * *` |
| `server.scheduler.tasks.backup_hourly.enabled` / `schedule` | `false` / `@hourly` |
| `server.scheduler.tasks.disk_check.enabled` / `schedule` | `true` / `@every 5m` |
| `server.scheduler.tasks.database_check.enabled` / `schedule` | `true` / `@every 1m` |
| `server.scheduler.tasks.healthcheck_self.enabled` / `schedule` | `true` / `@every 5m` |
| `server.scheduler.tasks.tor_health.enabled` / `schedule` | `true` / `@every 10m` |
| `server.scheduler.tasks.i2p_health.enabled` / `schedule` | `true` / `@every 10m` |

Every task also accepts `server.scheduler.tasks.{id}.timeout`, a positive
duration that defaults to `1h` and limits one run. Schedules accept cron
expressions and the `@hourly` / `@every` forms documented in AI.md PART 18.

### Maintenance defaults

| Setting | Default |
|---|---|
| `server.maintenance.self_healing.retry_interval` / `max_attempts` | `30s` / `0` (unlimited retries) |
| `server.maintenance.cleanup.disk_threshold` / `log_retention_days` | `90%` / `7` days |
| `server.maintenance.notify.on_enter` / `on_exit` | `true` / `true` |
| `cli.binary_download.dir` | `{data_dir}/cli` |
| `cli.binary_download.require_auth` | `false` |

### Branding, search metadata, browser, and data provider

| Setting | Default |
|---|---|
| `server.branding.title` | `{project_name}` |
| `server.branding.tagline` / `description` / `favicon` / `logo` | `""` each |
| `server.seo.keywords` | `[]` |
| `server.seo.author` / `og_image` / `twitter_handle` | `""` each |
| `server.seo.title_separator` | ` - ` |
| `server.seo.meta_tags` | `{}` |
| `server.seo.canonical` | `""` |
| `server.seo.noindex` | `false` |
| `server.seo.opengraph.enabled` / `type` / `site_name` | `true` / `website` / `""` |
| `server.seo.twitter.enabled` / `card` / `creator` | `true` / `summary_large_image` / `""` |
| `web.ui.theme` / `accent` | `dark` / `""` |
| `web.robots.allow` / `deny` | `[/, /api]` / `[/debug]` |
| `data.cve.api_key` | `""` |

Operator page content may be set in `server.yml` or any `server.d/` drop-in
under `server.branding.content`; the server does not generate a drop-in. `about`, `privacy`, and `terms` accept `md` (the default),
`html`, or `txt` with either a single body or a language map containing an
optional `default`. `header` and `footer` accept sanitized HTML only. About and
Privacy extend their built-in pages, Terms replaces its built-in page, and
Footer branding appears above the always-present application footer. A
whitespace-only Footer body suppresses the branding block.

## CLI profile defaults

`timezones-cli` creates `cli.yml` under the user configuration directory.
An explicitly selected `--config` path is used instead. Empty server fields
such as `server.primary` remain empty unless provided by a profile, environment,
or flag.

| Setting | Default |
|---|---|
| `server.api_version` | `v1` |
| `server.timeout` | `30s` |
| `server.retry` / `server.retry_delay` | `3` / `1s` |
| `auth.token` / `auth.token_file` | `""` / `""` |
| `output.format` / `output.color` / `output.pager` | `table` / `auto` / `auto` |
| `output.quiet` / `output.verbose` | `false` / `false` |
| `tui.enabled` / `tui.theme` / `tui.mouse` / `tui.unicode` | `true` / `dark` / `true` / `true` |
| `display.mode` | `auto` |
| `logging.level` | `warn` |
| `logging.file` | `""` (uses `{user_log_dir}/cli.log`) |
| `logging.max_size` / `logging.max_files` | `10MB` / `5` |
| `cache.enabled` / `cache.ttl` / `cache.max_size` | `true` / `5m` / `100MB` |
| `debug` | `false` |
| `update.auto` / `update.check_interval` | `false` / `per_invocation` |
| `defaults.lang` / `defaults.limit` | `auto` / `20` |

The CLI creates config, data, cache, and log directories with mode `0700` and
the profile and log file with mode `0600` on Unix-like systems.
`output.pager: auto` uses `less` or `more` when output exceeds the terminal
height; `always` uses a pager whenever stdout is a terminal, and `never` writes
directly. If neither pager is installed, output goes directly to stdout.
The CLI checks the selected server's published release on each invocation.
`update.auto: true` installs an available update without prompting only for
noninteractive runs; interactive runs prompt, while `--update yes` installs
without prompting and `--update check` only reports availability. The CLI
follows the release channel of the server it talks to; there is no CLI-side
channel setting. `update.check_interval` is always `per_invocation`.

## Environment variables

### Server

Every-start variables override file values and are never saved:

| Variable | Effect |
|---|---|
| `NO_COLOR` / `TERM` | A non-empty `NO_COLOR` disables color and emojis with no override; `TERM=dumb` disables automatic color and emojis, while `--color=on` may restore color on a TTY only when `NO_COLOR` is unset. |
| `DOMAIN` | FQDN override for hostname resolution. |
| `PORT` / `LISTEN` | Listener port/address; command-line flags take precedence. |
| `MODE` / `DEBUG` | Run mode and debug flag. |
| `PID_FILE` | PID file path; `--pid` takes precedence. |
| `TZ` | Time zone used for server time formatting. |
| `CONFIG_DIR`, `DATA_DIR`, `CACHE_DIR`, `LOG_DIR`, `BACKUP_DIR`, `DATABASE_DIR` | Locate configuration, data, cache, logs, backups, and SQLite files. |
| `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_CACHE_HOME` | Unix user-directory bases. |
| `APPDATA`, `LOCALAPPDATA`, `PROGRAMDATA`, `USERPROFILE`, `SystemDrive` | Windows application-directory bases. |
| `HOSTNAME` | Candidate public host during URL resolution. |
| `INVOCATION_ID`, `RC_SVCNAME`, `KUBERNETES_SERVICE_HOST`, `container` | Runtime, service, and container detection; not application settings. |

These variables are init-only and seed configuration on the first run only:

| Variable | Seeded setting |
|---|---|
| `APPLICATION_NAME` / `APPLICATION_TAGLINE` | `server.branding.title` / `server.branding.tagline` |
| `DB_TYPE` / `DATABASE_DRIVER` | `server.database.driver`; `DB_TYPE` wins and `DATABASE_DRIVER` is a deprecated alias |
| `DB_HOST` | `server.database.url` for a SQLite file path or a libSQL host |
| `DB_TOKEN` | `server.database.token` in `secrets.yml` for libSQL |
| `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD` | Unsupported by the SQLite and libSQL drivers; ignored with one warning naming the variables |
| `DATABASE_URL` / `CACHE_URL` | `server.database.url` / `server.cache.url`; credential-bearing URLs are stored in `secrets.yml` |
| `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER` | Separate `server.cache` fields; `CACHE_HOST` without a type selects Valkey, and a `unix://` host is saved as the cache URL |
| `CACHE_PASSWORD` | `server.cache.password` in `secrets.yml` |
| `I2P_ENABLED` | `server.i2p.enabled` |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_TLS` | Corresponding SMTP settings under `server.notifications.email.smtp` |
| `SMTP_PASSWORD` | `server.notifications.email.smtp.password` in `secrets.yml` |
| `SMTP_FROM_NAME` / `SMTP_FROM_EMAIL` | `server.notifications.email.from.name` / `.from.email` |

`DATABASE_URL` takes precedence over all `DB_*` variables and causes one
warning naming the ignored variables. `DB_TYPE` and `DB_HOST` can select
SQLite or remote libSQL on first run; `DB_TOKEN` seeds the libSQL token in
`secrets.yml`. These database variables are ignored after first run.

`CACHE_URL` takes precedence over all `CACHE_*` variables and causes one
warning naming the ignored variables. Otherwise `CACHE_*` seeds the separate
cache fields on first run; `CACHE_PASSWORD` is stored in `secrets.yml`. These
cache variables are ignored after first run.

After the first run, these variables are ignored; change the settings in the
configuration files. Empty variables do not seed a value. An unset `SMTP_HOST`
leaves SMTP autodetection enabled.

The container entrypoint defaults these directory variables to
`CONFIG_DIR=/config/timezones`, `DATA_DIR=/data/timezones`,
`CACHE_DIR=/data/timezones/cache`, `LOG_DIR=/data/log/timezones`,
`DATABASE_DIR=/data/db/sqlite`, and `BACKUP_DIR=/data/backups/timezones`.
Explicit environment values override these defaults.

The server does not support a generic environment variable for every YAML
leaf.

### CLI

The CLI uses Viper automatic environment mapping with prefix `TIMEZONES_` and
`.` to `_` key conversion, so profile keys can be overridden using their
corresponding upper-case names (for example, `TIMEZONES_SERVER_TIMEOUT`).
Explicitly read variables are:

| Variable | Effect |
|---|---|
| `TIMEZONES_SERVER_PRIMARY` | Primary server URL |
| `TIMEZONES_TOKEN` / `TIMEZONES_AUTH_TOKEN` | API token, checked in that order |
| `TIMEZONES_LANG` | Output language |
| `TIMEZONES_FORMAT` | Output format |
| `LANG` | Locale fallback when CLI language is `auto` |
| `NO_COLOR` / `TERM` | Disable automatic terminal color; `NO_COLOR` also disables emojis and cannot be overridden |
| `COLORFGBG` | Terminal background-color detection for automatic theme selection |
| `SHELL` | Shell selection for shell integration output |
| `SSH_CLIENT` / `SSH_TTY` / `SSH_CONNECTION` / `MOSH` / `SESSIONNAME` / `STY` / `TMUX` | Detect SSH, Mosh, screen, tmux, and Windows Remote Desktop sessions when selecting GUI or terminal mode |
| `DISPLAY` / `WAYLAND_DISPLAY` / `OS` / `TERM_PROGRAM` / `__CFBundleIdentifier` / `XPC_SERVICE_NAME` | Detect a local desktop for GUI availability |
| `XDG_CONFIG_HOME` | Unix user configuration directory base |
| `APPDATA` / `LOCALAPPDATA` | Windows configuration and data/cache/log directory bases |

## Command-line flags

### Server binary

| Flag | Effect |
|---|---|
| `--help`, `-h` | Show server help; command help is available with `--help` on that command |
| `--version`, `-v` | Print build version information |
| `--status` | Show server status and health |
| `--shell completions [SHELL]` | Print shell completions; detects the shell when omitted |
| `--shell init [SHELL]` | Print shell initialization for `eval`; detects the shell when omitted |
| `--mode {production\|development\|debug}` | Select application mode; default is `production` |
| `--config` | Configuration directory |
| `--data` | Data directory |
| `--cache` | Cache directory |
| `--log` | Log directory |
| `--backup` | Backup directory |
| `--pid` | PID file path |
| `--address` | Listener address; defaults to `[::]`, with `0.0.0.0` when IPv6 is unavailable |
| `--port` | Listener port; defaults to an unused 64xxx port on hosts and `80` in an application container |
| `--baseurl` | URL path prefix; default is `/` |
| `--daemon` | Detach from the terminal where supported |
| `--debug` | Enable debug mode |
| `--i2p[=BOOL]` | Override whether to start I2P; default is on in an application container when not explicitly configured |
| `--color {auto\|on\|off}` | Select output color behavior; accepts any documented truthy or falsey value and never overrides `NO_COLOR` |
| `--lang CODE` | Select output language; default is automatic from `LANG` |
| `--service {--install,--uninstall,--disable,start,stop,restart,reload,--help}` | Service manager operation |
| `--maintenance {backup,restore,update,mode,setup,pgp,security,secret,token,data,compliance,scheduler,email,tor,--help} [value/action]` | Run an operator maintenance command; see `timezones --maintenance --help` for subcommands |
| `--update [check\|yes\|branch stable\|beta\|devel]` | Check or apply an update |

`--service` accepts exactly one command value: `start`, `restart`, `stop`,
`reload`, `--install`, `--uninstall`, `--disable`, or `--help`. See the server
binary's `--help` output for the complete top-level flag summary.

### `timezones-cli`

| Flag | Effect |
|---|---|
| `--config` | CLI profile path |
| `--help` | Show CLI help (Cobra built-in) |
| `--version` | Show CLI version (Cobra built-in) |
| `--server` | Server URL |
| `--token` / `--token-file` | Token value or token file |
| `--lang` | Output language |
| `--output {table,json,plain}` | Output encoding |
| `--color {auto,on,off}` | Color selection; any documented truthy or falsey value is accepted |
| `--limit` | Maximum result count |
| `--debug` | Enable client debug output |
| `--shell completions [SHELL]` | Print completion script to stdout; auto-detects from `$SHELL` when omitted |
| `--shell init [SHELL]` | Print an eval-ready shell integration command; `sh`, `dash`, and `ksh` emit a safe no-op comment |
| `--shell --help` | Show shell integration help |
| `--update {check,yes}` | Check for or install a CLI update |
| `list --page` | List page number; default `1` |
| `list --utc-offset` | Filter by UTC offset |
| `list --isdst {true,false}` | Filter daylight-saving records |
| `token create --name` / `--expires` | Linked-token name and optional expiry (`7d`, `30d`, `90d`, `1y`, `never`) |
| `token revoke --confirm` | Confirmation text for revoking the primary token |
