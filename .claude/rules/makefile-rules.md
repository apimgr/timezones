# Makefile Rules (PART 25)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never add Makefile targets beyond `build`, `test`, `release`, `docker`, `clean`, and `help`; `help` is the default and there is no `all` target.
- Never call Makefile targets from CI/CD; workflows run explicit commands directly in the toolchain container.
- Never use host Go for builds, tests, or package-aware tooling.
- Never let Makefile output, caches, coverage, or runtime/test data enter the checkout or unscoped temporary paths.
- Never make local `release` tag or publish anything; CI owns release publishing.
- Never copy or symlink built binaries into system paths or between output trees.
- Never clean beyond `$PROJECT_TMP_DIR/go/bin/` and `$PROJECT_TMP_DIR/go/release/`.

## CRITICAL - ALWAYS DO

- Use the Docker `casjaysdev/go:latest` toolchain for every build/test target, with `CGO_ENABLED=0`, `GOFLAGS=-buildvcs=false`, explicit build metadata, and project-scoped caches/output.
- Resolve project name/org from IDEA.md, then Git remote, then project path; do not hardcode project identity.
- Build server and companion client for the specified eight OS/architecture combinations; build optional GUI CLI variants only as the relevant binary rules specify.
- Keep debug builds unstripped under `$PROJECT_TMP_DIR/go/bin/` and production builds stripped under `$PROJECT_TMP_DIR/go/release/`.
- Keep `make test` as the prescribed local Phase 1 and Phase 2 basic tier: `go vet`, `staticcheck`, `govulncheck`, ShellCheck/shfmt for test scripts, Go tests with coverage, and basic binary checks.
- Enforce at least 60% Go statement coverage; keep coverage output outside the checkout.
- Make `make docker` build the local-platform image and run its image checks, including required overlay binaries and Tor health.
- Keep `release.txt` local-only; resolve local version as explicit `VERSION`, then non-empty `release.txt`, then the devel commit ID. CI never reads either source.
- Treat `site.txt` as optional user-supplied metadata; never invent or write its URL.

## Key Rules

- Only numeric SemVer tags receive a `v` prefix; text channels such as `beta` and `devel` never do.
- A local release build produces artifacts, source archive, and checksums only; CI handles tags, publishing, and releases.
- `clean` is limited to the two prescribed output directories and builds nothing.
- Full system service tests use the prescribed Incus environments; `make test` is not a substitute for all OS or browser E2E tiers.

For complete details, see AI.md PART 25.
