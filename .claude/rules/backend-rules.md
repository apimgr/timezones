# Backend Rules (PART 9, 10, 11, 31)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never expose stack traces, secrets, raw tokens, private paths, personal data, security-report contents, or unredacted internal errors in public responses or logs.
- Never retry a non-idempotent request after it may have reached the peer. Never bypass request limits, authorization, CSRF/origin checks, or private `no-store` controls.
- Never concatenate untrusted SQL, follow nested symlinks during owned-tree repair, extract archives without traversal/size limits, or process rich content without the prescribed sanitization.
- Never embed changing security databases or let optional overlay failures crash the server.
- Never use Tor as a relay, exit node, general proxy, or for destinations chosen by inbound visitors; never expose overlay hostnames without explicit opt-in.

## CRITICAL - ALWAYS DO

- Return the canonical `{ok,error,message,details?}` API error envelope, correct HTTP status, actionable public messages, and safe request-correlated internal logs. Retry only idempotent operations or requests proven not to have reached the peer.
- Use prepared SQL, idempotent schema migrations, transactions, bounded queries, and configured connection pools. Preserve SQLite's WAL/concurrency contract and support the documented SQLite and remote database drivers.
- Use typed/cache-safe data, documented TTLs and invalidation, ETags, stamped immutable assets, `no-store` HTML/private responses, and the safe version-purge contract.
- Apply public-data tiers, operator/owner token boundaries, constant-time secret checks, redaction, security headers/CSP, audit events, rate limits, and abuse protections from the mapped PARTs.
- Treat external content, paths, uploaded archives, and private file delivery as untrusted; enforce limits and atomic replacement before persistent changes.
- Keep logs structured, rotated, access-controlled, and tamper-evident where required. Health and diagnostics expose only their specified safe fields.
- Implement the required Tor hidden-service integration (enabled by default when the binary is available) as a dedicated app-owned process; missing/unhealthy Tor degrades its feature and never prevents server startup. I2P is optional: default off on bare metal/VM and on in application containers; select a provider before allocating ports or writing config.
- Bind overlay backends to dedicated loopback ports. Tor uses a dedicated PROXY-aware backend and localhost auto control port; I2P uses a separate plain backend. Never expose either backend directly.

## Key Rules

- Database and cache behavior must preserve documented defaults, failure states, migrations, isolation, timeout, and retention semantics.
- Keep untrusted HTML/Markdown on the approved Goldmark/Bluemonday path; render operator-authored page content only through the designated helper.
- Persist security datasets outside the binary. Update each dataset atomically and advance its own freshness marker only after replacement succeeds; retain last-good data on failure.
- Overlay addresses are advertised only when their corresponding `expose` setting is true. Public health is aggregate and must not include error strings, secrets, or private topology.
- Tor and I2P own only their app-scoped listener/process lifecycle. Reap only correctly identified stale child processes and terminate managed children on shutdown.

For complete details, see AI.md PART 9, 10, 11, 31.
