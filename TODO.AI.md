# AI.md implementation follow-up

## P1 — Remaining specification requirements

Dependency order: complete configuration provenance and path handling (items 1–4) before integrating database recovery (items 6–7). Update recovery (item 5) and frontend work (items 8–10) are independent and can proceed alongside that foundation. Finish with the required verification and FINAL CHECKPOINT review.

1. Complete the real-empty key catalogue and validate environment/flag overrides with correct provenance and lower-layer shadowing.
2. Finish legacy-key migration handling: preserve comments attached to renamed keys and provide a read-only fallback that still loads migrated values in memory. Unrelated file content and exact `.bak` copies are preserved now.
3. Expose the effective source for every merged key in configuration diagnostics, with secrets always masked.
4. Implement the PART 8 symlink rules for app-owned directories and files, including external targets, target permissions, dangling links, atomic writes through links, and read-only nested drop-ins. The current loader still rejects several symlinked paths and confines drop-in targets to `server.d/`.
5. Implement the PART 22 pending-update recovery flow for Windows services and per-user installs, including one-shot attempt markers, readiness supervision, rollback, and notification handoff. The updater currently has no pending-update marker or recovery state machine.
6. Make a rejected database URL or incomplete `DB_*` connection start in database maintenance mode with the health endpoint available. The current server startup returns an initialization error when `database.Open` fails.
7. Implement the remote libSQL local SQLite mirror, journaled degraded writes, conflict-safe replay, full resynchronization, secret handling, and database fallback health reporting. The current database package has no mirror or replay subsystem.
8. Move the server-rendered page templates to the required base/public/account/admin layouts and shared partials, and render the homepage from the homepage data contract using catalog components. The app currently uses a single conditional `base.html` and project-specific home markup.
9. Reconcile all template classes with the CSS component catalog and implement its CSS lint/conformance gate. Navigation now uses `.nav-link` with `aria-current` and the URL-list classes have component rules. The shared header is one-row, has an icon-only preferences link, and omits its theme form on Preferences; the cookie banner still lacks the required banner-dock, manage-preferences control, and granular preferences dialog.
10. Complete service-worker public-page variant caching and invalidation, including server response headers and page-to-worker variant messages. Navigation retry and translated offline/unavailable fallbacks are implemented; cached page variants remain URL-keyed.
