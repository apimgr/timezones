# Configuration model follow-up

## P1 — Remaining specification requirements

1. Make invalid and empty values fall through to the next valid lower layer, including shadowing rules for environment and flag values.
2. Change legacy-key migration to preserve comments and unrelated file content, with exact backups and read-only fallback behavior.
3. Expose the effective source for every merged key in configuration diagnostics, with secrets always masked.
