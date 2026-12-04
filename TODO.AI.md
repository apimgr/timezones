# AI.md configuration and runtime follow-up

## P1 — Remaining specification requirements

1. Complete the real-empty key catalogue and validate environment/flag overrides with correct provenance and lower-layer shadowing.
2. Finish legacy-key migration handling: preserve comments attached to renamed keys and provide a read-only fallback that still loads migrated values in memory. Unrelated file content and exact `.bak` copies are preserved now.
3. Expose the effective source for every merged key in configuration diagnostics, with secrets always masked.
4. Implement the PART 8 symlink rules for app-owned directories and files, including external targets, target permissions, dangling links, atomic writes through links, and read-only nested drop-ins. The current loader still rejects several symlinked paths and confines drop-in targets to `server.d/`.
