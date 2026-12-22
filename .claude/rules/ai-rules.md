# AI Assistant Rules (PART 0, 1)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never edit `AI.md`; it is the read-only template source of truth. `SPEC.md` overrides it only for project-specific rules.
- Never guess about requirements, behavior, data, paths, or defaults. Read the relevant spec and source; ask when still unclear.
- Never skip required reads, repository-wide topic inventory, tests, or verification; never claim a check that did not pass.
- Never add undocumented behavior, unrequested features, stubs, TODO/FIXME/HACK markers, or commented-out code.
- Never weaken authentication, authorization, TLS, CSRF, CSP, CORS, rate limits, input validation, sanitization, or least privilege to improve convenience.
- Never disclose secrets, credentials, internal paths, infrastructure details, or stack traces to clients.
- Never add AI attribution to source, comments, commits, PRs, documentation, or changelogs.
- Never use plain `git commit` or `git push`; follow the project's required `gitcommit` workflow and branch rules.
- Never install or run Go on the host; build and test in the required Docker/Incus environment.

## CRITICAL - ALWAYS DO

- Read the complete relevant AI.md PART and follow its references before each task. Treat `IDEA.md` as WHAT and AI.md as HOW; preserve project variables and keep business logic in IDEA.md.
- Before changing a topic, inventory its names, synonyms, files, limits, and rule words across the project; read and account for every hit before and after the change.
- Read each file before editing. Search for reusable implementations before creating new ones. Preserve user changes and keep the change set scoped.
- Complete one feature or fix before moving to another. Every few changes, re-check the implementation against the spec. Surface findings while fixing them.
- Test and lint through the prescribed project gates; verify actual behavior and output. Check relevant FINAL CHECKPOINT items before completion.
- Use `TODO.AI.md` only for unfinished implementation work and remove completed entries in the same change. Keep human-owned TODO files intact.
- Use temporary `AUDIT.AI.md` only for an explicit audit with more than five findings; delete it when resolved. Do not create general report files.
- Search and read before every change: enumerate the topic's names, synonyms, filenames, numbers, limits, and rule words across code, tests, docs, config, templates, examples, CI, Makefiles, instructions, IDEA, TODO, and specs; classify every hit, update all rule statements, then search again and account for remaining matches.
- Keep all source and docs in the project; put generated, runtime, build, test, and report artifacts in the project-scoped OS temp directory.
- Treat the server as internet-facing unless the user explicitly defines a private deployment. Make the safe path easier without weakening controls.
- Translate all new or changed user-facing text in every project locale in the same change. Logs, internal errors, tests, machine-readable values, and license-fixed text are exempt.
- Use the required human-readable naming, comment placement, formatting, file endings, and complete implementations from the spec.

## Key Rules

- Every feature is served through the browser/PWA, API, and required companion CLI. Pair public pages with APIs and user-facing APIs with pages; only documented machine-only or privileged API-only routes are exceptions.
- Explicit `Accept` format wins content negotiation; a recognized HTTP-tool User-Agent selects plain text only when no explicit format is requested. Empty/missing User-Agent alone does not identify an HTTP tool.
- Keep public errors generic and localized; put actionable diagnostic details in logs and operator-only output. Never reveal whether a protected resource/token exists or expose internal paths, stack traces, or dependency details.
- If AI.md is newer than `.claude/rules/`, refresh all 13 rule files from their mapped PARTs; each has the required header, warning, NEVER/ALWAYS sections, summary, references, and is at most 200 lines.
- `SPEC.md` outranks AI.md for project-specific rules; IDEA.md does not override either. Never change AI.md in a project.
- Read project loaders, TODO files, and applicable memory at session start as directed by project instructions. Do not put project history in `.claude/memory/` that duplicates AI.md or rule files.
- On an explicitly requested audit, verify code, docs, infrastructure, rule files, and FINAL CHECKPOINT; fix findings rather than only reporting them.
- For a spec defect or contradiction, stop that implementation, explain the exact issue, and ask before deviating. Never write an exception into SPEC.md without the user's approval.
- Use clear, intent-revealing names; avoid ambiguous generic names and abbreviations except the documented Go-local `cfg` exception and standard technical acronyms.
- Use request-aware URL construction for absolute URLs; use the template `path` helper for same-origin links, forms, and assets.
- Keep README, docs, Swagger/OpenAPI, GraphQL, and actual behavior synchronized. Follow the README section order and project-specific URL rules in PART 1.

For complete details, see AI.md PART 0, 1.
