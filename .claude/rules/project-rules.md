# Project Rules (PART 2, 3, 4)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never change the project license from MIT or omit required third-party notices and copyright/license conditions.
- Never embed third-party data, text, assets, or other content without verified redistribution terms, provenance, and required attribution. Attribution alone does not grant permission.
- Never add unapproved or CGO-dependent Go libraries. Never use `mattn/go-sqlite3`, `tursodatabase/go-libsql`, `lib/pq`, or another library forbidden by PART 3.
- Never add `cmd/`, `internal/`, or `pkg/`; application source belongs under `src/`.
- Never put generated files, build output, runtime data, test state, caches, logs, or secrets in the checkout. Never gitignore the committed `docker/rootfs/` overlay.
- Never derive stable on-disk identity from a renamed repository or hardcode `{project_name}` / `{project_org}` over IDEA.md values.
- Never use `/config/**` or `/data/**` as native host paths; they are container-only.
- Never mix operator-editable configuration, application-managed data, logs, and backups in one directory.

## CRITICAL - ALWAYS DO

- Keep the required project layout and Go source in `src/`; keep Docker files and the committed container overlay in `docker/`, documentation in `docs/`, and tests in `tests/` or beside Go source.
- Resolve `project_name`, `project_org`, `internal_name`, and `internal_org` from IDEA.md `## Project variables` first. Use the git remote and then directory path only as inference fallbacks during setup.
- Treat `internal_name` and `internal_org` as stable identities. Change them only for an explicit user-directed rename or a fork's first setup; migrate all dependent paths and service identifiers together.
- Support Linux, macOS, Windows, and FreeBSD builds on amd64 and arm64. Keep code portable across those targets.
- Build statically with `CGO_ENABLED=0` inside `casjaysdev/go:latest`; use the latest stable Go version without pinning it in docs or CI. Use `modernc.org/sqlite` and the approved pure-Go libraries from PART 3.
- Use the OS-specific root/user paths in PART 4. Docker uses `/config/{project_name}` and `/data/{project_name}`; its default SQLite directory is `/data/db/sqlite`.
- Use `{config_dir}` for user-editable configuration, `{data_dir}` for application-managed state, `{log_dir}` for logs, and `{backup_dir}` for backups.
- Keep `.gitignore` and `.dockerignore` aligned with PART 3. `.gitignore` starts with the required timestamp header and literal `ignoredirmessage`; `.dockerignore` excludes runtime/build/test/docs and AI config while retaining `README.md` and build inputs.
- Keep README and other docs aligned with the product and actual code. README follows PART 1's prescribed section order, with production before development and the official-site heading omitted when no site is defined.
- Keep `LICENSE.md` at the project root. Attribute every shipped dependency, preserve required notices, make BSD-3-Clause non-endorsement visible, and include Apache NOTICE when present.
- Use the compact third-party license table for 10+ dependencies when terms allow; use full-format notices only where legally required. Recheck versions and licenses when dependencies change.
- For code dependencies, review exact copyleft obligations before integration. Unknown license terms are not an exception. Embedded content needs verified origin, license, retrieval/modification records, and per-record source keys when applicable; `src/data/**.json` is explicitly outside that provenance requirement.

## Key Rules

- Project variables in `{braces}` are placeholders; unbraced paths are literal. UPPERCASE placeholders represent the same value in uppercase.
- The initial `internal_name` equals `project_name` and stays stable across ordinary renames. `{plist_name}` is derived as `io.github.{internal_org}.{internal_name}`.
- Server binary and client terminology for this project are `timezones` and `timezones-cli` (IDEA.md remains authoritative for project values).
- Native paths follow PART 4 for privileged and regular users on each OS. Backups use the system backup root when writable, otherwise the documented per-user root.
- The root files inventory is exhaustive; generated reports and outputs belong in the project-scoped temporary directory.

For complete details, see AI.md PART 2, 3, 4.
