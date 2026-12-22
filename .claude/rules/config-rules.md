# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never store server configuration in JSON, the database, or generated source. Operator-editable config is file-backed YAML.
- Never create a commented configuration template, generate `server.d/` drop-ins, split settings between files, or move settings between `server.yml` and drop-ins.
- Never store credentials in `server.yml`, drop-ins, logs, docs, command output, or the database URL after normalization. Credential keys belong in `secrets.yml` and must be redacted.
- Never use inline YAML comments; place comments above their setting.
- Never silently ignore unknown or invalid values. Never fail startup for ordinary invalid settings; warn once and fall through to the next lower layer.
- Never replace a malformed non-empty `server.token` with a generated token. Never enable debug endpoints implicitly or let development/debug mode bypass authentication, authorization, rate limits, or sanitization.
- Never trust forwarded headers from an untrusted proxy or use an invalid public cleartext database URL.
- Never add config keys, aliases, defaults, environment variables, or modes not defined in AI.md.

## CRITICAL - ALWAYS DO

- Use `server.yml` as the base config, optional `{config_dir}/server.d/*.yml` or `*.yaml` drop-ins as overrides, and `secrets.yml` for credentials. A fresh install writes only `server.yml` and `secrets.yml`.
- Merge precedence from lowest to highest: built-in defaults, `server.yml`, drop-ins in byte-wise filename order, `secrets.yml`, every-start environment variables, CLI flags. Maps merge recursively; higher scalars and lists replace lower values.
- Treat missing, null, empty, and invalid values as documented per-key. Invalid values warn once with file, line, and key, then the lower layer applies. A parse-failed file contributes nothing; a malformed `server.token` fails closed and reports degraded health.
- Keep init-only environment variables limited to first-run seeding. Directory variables apply every startup and follow the specified CLI/environment/config/platform precedence.
- Use only documented config keys and built-in defaults. Validate values at load, preserve key/source behavior, and follow the documented reload and maintenance behavior.
- Apply path normalization and traversal protections to every configured/request-derived filesystem path. Keep runtime paths aligned with PART 4.
- Resolve database and cache connection settings using the specified URL/separate-field rules. Keep secrets out of URLs/logs; reject unsafe public cleartext libSQL URLs. Invalid database URLs enter maintenance mode instead of stopping startup.
- Keep reverse-proxy-derived URLs and client IPs tied to explicitly trusted peers. Validate base URL, forwarded prefix, and proxy settings before use.
- Enforce request limits, rate limits, compression and security header settings from the documented values. Never create an unbounded request queue.
- Keep notifications, contact, tracking, privacy/consent, cache, Tor, and I2P settings within their documented behavior and privacy rules; never expose private recipient or webhook values.
- Resolve application mode in this order: `--mode`, `MODE`, `server.mode`, then `production`. Resolve debug independently: `--debug`, non-empty `DEBUG`, `MODE=debug` default, then false.
- Treat `debug` mode as an explicit mode, not an automatic state. It defaults debug on, but an explicit `--debug` or non-empty `DEBUG` wins, including `DEBUG=false`.
- Keep the three modes (`production`, `development`, `debug`) separate from the debug flag. Development does not disable or relax rate limits or security checks.
- In production, keep debug/pprof endpoints off, errors generic, rate limits enforced, security headers enabled, and sensitive data hidden. Debug diagnostics never bypass auth or reveal credentials.

## Key Rules

- `CONFIG_DIR` / `--config` locate `server.yml`; `config.dir` is informational and is not used to locate the file. `DATABASE_DIR` selects the SQLite directory and has no config key.
- Config precedence and per-key semantics are exact; changing an environment variable or CLI flag may shadow file values, which are then not validated until the override is removed.
- The first run generates missing credentials and persists them safely. Missing or empty `server.token` is generated; malformed non-empty token stays intact and authentication fails closed.
- `server.baseurl` follows the specified trusted proxy header/config/default order and is normalized. Build absolute URLs from the request-aware URL helper; use origin-relative template paths for same-origin HTML links.
- The mode and debug flags are not interchangeable: `server.mode` has no debug-flag setting. `DEBUG` set to an empty string counts as unset; truthy/falsy values are normalized as specified.
- Configuration is operator-managed with files/CLI; there is no admin web panel for editing configuration.
- Check PART 5's configuration key catalogue and PART 12's validation rules before adding or changing a key. Keep operator docs synchronized with the exact key, default, precedence, validation, and failure behavior.

For complete details, see AI.md PART 5, 6, 12.
