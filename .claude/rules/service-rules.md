# Service Rules (PART 23, 24)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never detect `su` as proof that elevation is available or use it to trigger a prompt; it is only a final interactive fallback after consent.
- Never request elevation in a background or non-interactive process, or pass/capture/store a password in application arguments, environment, or input.
- Never prompt when the platform has no permitted escalation method; report an informative error or install a user service when supported.
- Never assume systemd, OpenRC, SysVinit, runit, s6, rc.d, launchd, or Windows Service support exists without the specified detection.
- Never treat OpenRC as SysVinit, or give a supervisor and the server the same PID file.
- Never keep the service running as root after privileged port binding when the required privilege drop is available.
- Never tighten systemd `ProtectSystem` to `full` or `strict`; `/etc` must stay writable for account creation and config migration.
- Never remove user data or unrelated service/process state during install, disable, uninstall, or cleanup.

## CRITICAL - ALWAYS DO

- Check already-elevated state first. Detect elevation using each OS's exact rules; prompt only for an explicitly requested operation in an interactive context.
- Install a system service when elevated and a user service when not; run the same idempotent user/group and directory setup before first service start.
- Use the canonical service identity `{internal_name}` and platform paths; do not derive service identity from a mutable binary/repository name.
- Detect service managers in the prescribed order, checking running init state. Detect OpenRC before SysVinit and choose exactly one script at their shared path.
- Support systemd, OpenRC, SysVinit, runit, s6, FreeBSD rc.d, macOS launchd, and Windows Service with their specified lifecycle behavior.
- Make install, uninstall, enable, disable, start, stop, restart, reload, and status idempotent and bounded; report platform/service errors clearly.
- Create per-service directories before sandboxing/starting, assign the required ownership and modes, and clean only exact service artifacts owned by the operation.
- Keep systemd's writable paths complete, including config/data/cache/log/run, database/backup paths as configured, and the binary directory for updates.
- Keep supervisor PID files separate from the server PID file; preserve signal forwarding and service-aware update restart behavior.
- Use the Windows Virtual Service Account `NT SERVICE\{internal_name}`; Unix services start elevated only long enough to bind ports and then drop privileges.

## Key Rules

- Existing system accounts are reused unchanged only when they meet the system-account constraints; never take over a human account. Newly created UID and GID match and avoid reserved service IDs.
- A permanent root/Administrator exception requires an explicit SPEC.md rule and a product reason in IDEA.md.
- An unavailable or failed elevation prompt is an ordinary failure, not evidence of capability.

For complete details, see AI.md PART 23, 24.
