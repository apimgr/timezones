# Docker Rules (PART 26)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never place Dockerfiles or Compose files in the repository root; all live under `docker/` and build-time overlays under `docker/rootfs/`.
- Never run AI test Compose workflows from the checkout or use production/development Compose files for automated tests.
- Never mount `docker/rootfs/` or any checkout path as runtime data; runtime volumes and test state belong under the project-scoped temp run directory.
- Never add a Dockerfile `USER` directive or create the application account in the image; the binary performs startup setup and drops privileges.
- Never replace the required entrypoint/tini/signal contract or rely on an init script for application initialization.
- Never omit Tor or I2P packages from a shipped image or add a runtime fallback for a missing binary.

## CRITICAL - ALWAYS DO

- Build a multi-stage image with `casjaysdev/go:latest` and a minimal `alpine:latest` runtime; compile statically with CGO disabled.
- Keep OCI metadata as build-time annotations for every architecture and the manifest index; pass explicit version, commit, build epoch, and validated official-site metadata.
- Install all required final-stage packages: `git`, `curl`, `bash`, `tini`, `tor`, `i2pd`, `tzdata`, and `ca-certificates`.
- Use `/usr/local/bin/entrypoint.sh` as the tini child, end the entrypoint with `exec`, expose internal port 80, set `STOPSIGNAL SIGRTMIN+3`, and retain the specified health-check timing.
- Let the binary create and secure runtime directories, configure overlays, and drop privileges; production runtime defaults to production mode.
- Keep production and development Compose files for human use and `docker-compose.test.yml` for AI/automated runs only.
- Run each test stack in a uniquely named project-scoped run directory, with its own network, containers, and volumes; remove only those exact resources on exit.
- After image builds, verify required commands exist and health reports Tor healthy within the specified bootstrap deadline when network is available. With no outbound network accept only starting/unavailable unless `REQUIRE_OVERLAY=1`; never accept an overlay error.
- Keep container paths, mounts, health, resources, logging, tags, and required package contract aligned across every image variant.

## Key Rules

- The build context is the repository root with `-f docker/Dockerfile`; `docker/rootfs/` is build-time content, never a runtime mount.
- Production and development Compose share service/network identity so accidental overlap fails; test names include a unique run ID.
- CI builds and validates both standard and devel images using pinned actions and manifest annotations; AI testing uses the compiled-binary integration suite too.

For complete details, see AI.md PART 26.
