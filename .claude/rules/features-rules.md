# Feature Rules (PART 17, 18, 19, 20, 21, 22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never use external cron or another external scheduler; the built-in scheduler owns all recurring tasks.
- Never treat GeoIP as authentication, authorization, or the sole access gate; missing or failed GeoIP data fails open.
- Never expose operator-only events in public UI notifications, API responses, metrics, or public headers.
- Never log, print, expose, or store notification, metrics, database, or backup credentials outside their required secrets locations.
- Never include security-report content in acknowledgement or status emails, and never queue a failed email send.
- Never bundle or auto-apply a jurisdictional GeoIP country list; never use the stale jsDelivr IP database packages or upstream `.sha256` sidecars.
- Never emit client IP addresses or other unbounded values as metrics labels.
- Never back up a remote database or derived SQLite mirror; never accept backup passwords from command-line arguments.
- Never install an update without validating its release ordering and SHA-256 checksum, preserving the previous binary, and supporting rollback.

## CRITICAL - ALWAYS DO

- Embed customizable email templates with working defaults; keep overrides under `{config_dir}/template/email/` and hot-reload them.
- Use the runtime SMTP transport-availability check. Auto-detected SMTP stays in memory; probe failures disable email without failing startup.
- For SMTP `auto`, use implicit TLS only on port 465; use EHLO and STARTTLS when offered on other ports, and never send AUTH before TLS.
- Log every operator event. Email only events in the decision matrix; send maintenance entry, exhausted self-healing, and recovery notices only to `contact.admin.email`.
- Validate templates before loading/saving; unknown variables, empty subject/body, and invalid syntax block the override. Render missing values as `n/a`, never literal placeholders.
- Keep public WebUI notices to visitor toasts and server-rendered banners; persist banner dismissal in the visitor cookie, with no notification center or operator events.
- Isolate every scheduler task with panic recovery, persist task state and locks, bound execution, retry as specified, and mark interrupted runs without counting them as failures.
- Download GeoIP databases from the canonical GitHub release source, validate MMDB type/metadata/known-address lookup, then atomically replace; stale/missing data degrades only GeoIP.
- Keep GeoIP country/content lists empty by default; private IPs are not looked up, and allowed requests continue through authentication and the rest of the security pipeline.
- Keep metrics internal and protected by separate constant-time bearer tokens for Prometheus, Grafana, and Loki; Loki status returns no log content, target URL, credentials, or raw error.
- Implement every required metric with bounded labels and the specified Prometheus, Grafana dashboard, and Loki status formats.
- Verify backups by manifest checksums and extraction before applying retention; enforce encryption, archive/path/size limits, and explicit restore authorization.
- Resolve updates by channel and release-order rules, download into project-scoped temporary storage, verify SHA-256, stage atomically, coordinate with the service manager, and roll back an unhealthy update.

## Key Rules

- Scheduled failure notices are deduplicated; backup and SSL failure emails suppress the generic scheduler error for that run.
- Database notification probes use the health check and scheduler cadence; remote mirror recovery is reported only after sync completes.
- Backup encryption passwords come from configured secrets for creation and `{PROJECT_NAME}_BACKUP_PASSWORD` or an interactive prompt for restore/testing; there is no password flag.
- Retention preserves valid rolling restore sets. A restore never replaces live data until archive verification succeeds.
- Update availability is operator-only and never appears in public responses. `devel` is the rolling channel; `daily`, `rolling`, `dev`, and `development` normalize to it.

For complete details, see AI.md PART 17, 18, 19, 20, 21, 22.
