# Development

Go builds and tests are run through the Docker toolchain configured by the Makefile. Do not install or invoke Go directly on the local system.

```sh
make build
make test
./tests/run_tests.sh
./tests/e2e.sh
./tests/incus.sh
make release
```

With `--debug` enabled, `/debug/components` renders the shared component state matrix for both themes and text directions; it requires the operator token.

`make build` creates debug binaries for the host and all eight distribution targets under the project-scoped temporary directory. `make test` runs Go vet, staticcheck, vulnerability and shell checks, unit tests, and the coverage threshold, then runs the basic binary checks. `make release` creates optimized production binaries, a source archive, and checksums without tagging or publishing. `./tests/run_tests.sh` checks CLI behavior, API routes, rendered pages, and content types inside Docker. `./tests/docker.sh`, `./tests/e2e.sh`, and `./tests/incus.sh` build any missing local-platform debug binaries directly with the Docker Go toolchain; test scripts never invoke Makefile targets. Test outputs and runtime data live under the project-scoped temporary `runs/` directory, while shared Go caches and local binaries live in their stable project-scoped directories. The Docker tests run binaries in an isolated Alpine container. They check binary metadata and CLI basics, start the server with `--debug`, verify private permissions on generated secret storage, exercise operator, primary-owner, and linked-token authorization, confirm authenticated CLI timezone reads and token create/list/rename/revoke operations plus rejection of invalid credentials, check debug-route authorization and redaction, and verify Tor and I2P health fields and bootstrap state alongside public API and page routes. `TOR_WAIT` and `I2P_WAIT` set overlay startup ceilings (300 and 600 seconds by default); unavailable bootstrap is reported as skipped unless `REQUIRE_OVERLAY=1` is set. `./tests/e2e.sh` uses an isolated Docker network, the server runtime image, Chromium headless-shell, and the Go toolchain image to exercise server-rendered pages, browser interactions, JavaScript-disabled forms, localization, and responsive layouts. When Docker automatic address pools are exhausted, set `E2E_SUBNET` to an unused private CIDR (for example, `10.250.0.0/24`) so the script can create its isolated network explicitly. These Docker scripts require Docker, network access to pull the test images and Go modules, and available Docker resources.

`make docker` builds the current host platform locally, applies the required OCI metadata labels, and runs `tests/image.sh` against the resulting image. The image check confirms its required runtime commands and waits up to `TOR_WAIT` seconds (180 by default) for healthy Tor status. It reports an explicit skip when outbound networking is unavailable; set `REQUIRE_OVERLAY=1` to require Tor bootstrap.

`./tests/incus.sh [systemd|openrc|all]` runs the full application lifecycle in disposable Incus containers: Debian/Trixie with systemd and Alpine 3.25 with OpenRC. The default `all` mode runs both sequentially. Each container defaults to 2 CPUs, 6 GiB of memory, and CPU priority 2; `INCUS_CPUS`, `INCUS_MEM`, and `INCUS_CPU_PRIORITY` override those limits. The script builds the server and required companion CLI into a unique project-scoped run directory with the Docker Go toolchain. It needs an initialized Incus host with the `images:` remote and network access for guest package installation. `INCUS_OP_TIMEOUT`, `INCUS_INSTALL_TIMEOUT`, and `INCUS_RUN_TIMEOUT` set command, package-install, and full-run ceilings; `DOCKER_TIMEOUT` bounds the toolchain-container build. `REQUIRE_OVERLAY=1` makes the run require Tor and I2P checks, with `TOR_WAIT` and `I2P_WAIT` controlling their startup ceilings.

The server implementation is under `src/server/`; templates and static assets are embedded from `src/server/template/` and `src/server/static/`. Timezone lookup logic lives in `src/timezones/`, and the dataset is in `src/data/`.

When changing routes or user-facing behavior, update the README, this documentation set, and the relevant server-rendered pages together. Do not include credentials or private keys in changes.
# Frontend CSS conformance

The server package includes a pure-Go CSS parser and template-class conformance
test. It checks the embedded project stylesheets and ensures classes rendered
by templates have a matching project stylesheet selector. Run the normal
server test gate when changing templates or CSS.
