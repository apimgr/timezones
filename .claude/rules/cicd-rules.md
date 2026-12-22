# CI/CD Rules (PART 27)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never invoke Makefile targets or require a runner-host Go installation in CI; run explicit commands inside `casjaysdev/go:latest` jobs.
- Never use a mutable/unverified third-party GitHub Action reference; pin every action to a verified full commit SHA and keep the SHA table synchronized.
- Never expose credentials in logs, artifacts, URLs, workflow files, examples, or generated environment files.
- Never scan only the current commit or use `default_branch` as the secret-scan base; derive event-specific base/head and scan full history on schedule/new branch.
- Never use runner-host caches or alternate cache paths in CI. GitLab uses no Go cache because workspace-relative cache paths would pollute the checkout.
- Never auto-cancel runs for a different ref, or skip required security, workflow-policy, test, lint, build, or image checks.

## CRITICAL - ALWAYS DO

- Keep workflows for GitHub Actions, GitLab CI, Gitea Actions, Forgejo Actions, and Jenkins. GitHub Pages docs deployment is GitHub-only.
- Use explicit Go build flags and build metadata; release, beta, devel, and Docker workflows build the full platform matrix. The CI build job is a compile gate for its container platform.
- Use canonical in-container Go cache paths; cold-cache builds must succeed. `site.txt` wins over provider metadata for `OFFICIAL_SITE`; validate any non-empty URL before passing it to env files, build args, or linker flags.
- On GitHub container jobs, set `options: "--user 0:0"`. Use least-privilege workflow permissions, concurrency controls, and bounded artifact retention.
- Run CI tests, lint, vulnerability scanning, secret scanning, workflow-policy validation, and conditional image scanning with provider-native syntax validation.
- Secret-scan public repository history with TruffleHog `verified,unknown` on ranges and `verified` on full-history runs, using `.github/trufflehog-exclude.txt` only for permitted non-production paths. Build credential-shaped test values at runtime; never exclude handwritten source/tests.
- Keep release/tag triggers, stable/beta/devel semantics, checksums, attestations/SBOM, OCI annotations, and published assets synchronized across supported providers.
- Validate `OFFICIAL_SITE` as a one-line HTTP(S) URL before use; fail the job if validation fails.

## Key Rules

- Documentation-only changes are filtered where specified; scheduled CI runs security jobs without unnecessary build/test jobs.
- Auto-cancel only older in-progress push runs on `main` for the same ref.
- Jenkins is the exception to provider job containers: labeled agents provide Docker and run the toolchain container explicitly.
- Provider workflows use direct commands and their native artifact/release mechanisms; never copy local Makefile behavior into CI.

For complete details, see AI.md PART 27.
