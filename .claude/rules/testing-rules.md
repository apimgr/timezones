# Testing Rules (PART 28, 29, 30)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never run project Go tools, binaries, tests, or package-aware linters on the host; use the prescribed Docker, Incus, or VM environment.
- Never write disposable runtime/test/build output into the checkout, host system paths, or an unscoped temp directory.
- Never run production/development Compose stacks for AI testing or use project-relative runtime mounts.
- Never treat unit tests as complete coverage of endpoints, browser behavior, OS/service behavior, or integration failures.
- Never hardcode user-facing strings, expose raw translation keys, omit locale parity, or load translation files in browser JavaScript.
- Never claim accessibility compliance from automated checks alone; do not make a GUI the sole path where the toolkit lacks a screen-reader bridge.
- Never put non-documentation files in `docs/`, invent a docs host, or require Read the Docs credentials for a build.

## CRITICAL - ALWAYS DO

- Keep runtime/build/test data under the stable project temp root and a unique run directory. Before cleanup, inspect and remove only exact task-owned resources.
- Run `make test` through the prescribed wrapper: `go vet`, `staticcheck`, `govulncheck`, ShellCheck/shfmt for test scripts, all Go tests, ≥60% statement coverage, then the basic binary checks.
- Test all endpoints and required failure behavior; add deterministic fixtures and local adapters for project-named dependencies.
- Keep systemd/OpenRC/service behavior in isolated Incus environments; use the required VM/hypervisor workflow only for VM/kernel tests. Do not silently skip an unavailable required backend.
- Use `docker-compose.test.yml` only inside a uniquely named, project-temp run. AI tests must not mount checkout paths; production/development Compose remain human-use only.
- Run browser E2E tiers under the `e2e` build tag: assert real server-rendered content without JS, exercise each IDEA.md feature end to end, then verify universal browser/accessibility/security coverage with deterministic fixtures.
- Build E2E dependencies and artifacts inside the toolchain container; save screenshots, HTML, logs, profiles, and coverage under the run directory.
- Keep MkDocs/ReadTheDocs source complete and behavior-accurate. Run the strict local docs build; build into temporary output. GitHub Pages is optional and its deploy job runs only when configured.
- Translate every human-readable string. Keep one shared embedded locale registry/files set, identical keys in every locale, English fallback, validated plural categories, and build-time key checks.
- Translate server-rendered HTML, API/GraphQL/OpenAPI descriptions, CLI/TUI output, and emails server-side; JavaScript receives only already-translated values in the rendered page.
- Support RTL from locale metadata, locale-aware numbers/dates, keyboard-only use, visible focus, WCAG 2.1 AA contrast, accessible names/landmarks/forms, and screen-reader announcements.
- Test layout at 320, 768, and 1280 px, including translated/RTL text and assets; include automated accessibility checks plus keyboard and screen-reader review.

## Key Rules

- Browser E2E has three mandatory tiers: SSR correctness, project feature scenarios, and universal coverage. Every IDEA.md feature gets a named scenario in each tier.
- Coverage must include every route, content negotiation, accessibility, security controls, service-worker lifecycle/offline behavior, and zero JavaScript console errors.
- A missing translation key in `en.json` is a build failure; every other locale matches the English key set and plural categories exactly.
- `docs/` describes the shipped browser, CLI, API, configuration, and public integration surfaces; generated OpenAPI/GraphQL is not a substitute for prose docs.

For complete details, see AI.md PART 28, 29, 30.
