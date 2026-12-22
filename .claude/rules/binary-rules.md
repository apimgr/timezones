# Binary Rules (PART 7, 8, 32)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never build, test, or execute Go binaries on the host; use the prescribed Docker or Incus environment.
- Never enable CGO or add an unapproved runtime dependency. The server is a static Go binary; Tor and I2P are managed external daemons, not linked libraries.
- Never omit `timezones-cli`, hand-roll the server's primary flag parser, or add top-level server flags or UI-mode flags absent from AI.md.
- Never leak credentials in CLI output, persist a valid one-run flag over an already valid config value, or write binaries/runtime data into the checkout.
- Never emit color or emoji to redirected stdout; a non-empty `NO_COLOR` overrides every color/emoji setting.

## CRITICAL - ALWAYS DO

- Build CGO-free static server and client binaries with embedded templates, static assets, and project data for all eight required OS/architecture targets.
- Show the actual executable name in help, version, errors, and identity checks; use the canonical project name in internal paths, identifiers, and versioned User-Agent values.
- Use stdlib `flag` for the single-command server. Route command-specific help before parsing value-taking flags; preserve the documented commands, streams, exit codes, and `NO_COLOR` behavior.
- Make server path creation, permissions, symlink resolution, PID checks, signals, daemonization, and startup degradation follow PART 8 exactly. Invalid values fall through to lower layers/defaults; only usage errors, an unbindable listener, unwritable data path, unreadable/uncreatable config directory, or an unfixable non-private private path stop startup.
- Keep the client API-compatible and implement documented profile/config, auth, update, command, format, completion, language, responsive TUI/GUI, setup-wizard, and headless behavior.
- Keep default server and CLI artifacts fully static and GUI-free. GUI support is a separate optional `gui`-tagged artifact for supported desktop platforms, still CGO-free; do not add Electron, web views, or cgo toolkits.
- Store CLI config and tokens with user-only permissions. Validate update checksums before replacing a binary; never log tokens.

## Key Rules

- Server binary: `timezones`; required companion client: `timezones-cli`.
- Client display mode is auto-detected; `display.mode` may force a supported mode, but there are no `--tui`, `--gui`, or `--mode` UI flags. `--help`/`--version` exit without opening an interface.
- A CLI command in a pipe/script uses plain output. No command in a headless non-interactive session is a usage error. The setup wizard is client-only; the CLI prints no startup banner.
- Respect `TERM=dumb`, `NO_COLOR`, documented output formats, clean JSON stdout, stderr diagnostics, and each command's documented exit codes.
- Keep client requests' User-Agent as `{project_name}-cli/{version}` and use only documented URL encoding and API behavior.
- Run all Go builds, tests, and binary execution through the prescribed isolated workflow.

For complete details, see AI.md PART 7, 8, 32.
