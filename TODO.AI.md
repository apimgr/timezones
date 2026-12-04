# Configuration model follow-up

## P1 — Remaining specification requirements

1. Treat empty values as missing except for spec-defined real-empty settings, and apply validation/shadowing rules to environment and flag overrides.
2. Change legacy-key migration to preserve comments and unrelated file content, with exact backups and read-only fallback behavior.
3. Expose the effective source for every merged key in configuration diagnostics, with secrets always masked.
