# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO

- Never keep obsolete project routes through redirects, aliases, compatibility shims, or deprecation periods. An explicit unversioned alias mounts the same handler as its canonical route.
- Never define route behavior in parallel registries or allow router, API inventory, OpenAPI, GraphQL, MCP, serializers, clients, or docs to drift.
- Never expose database DSNs, hostnames, proxy input, filesystem paths, credentials, internal errors, or unbounded list results in public API or health responses.
- Never treat `HEAD` as a state-changing `GET`, bypass TLS verification, start separate challenge sockets, silently fall back to another ACME challenge, or downgrade a failed HTTPS listener to HTTP.
- Never infer full external API compatibility from a request for feature or partial compatibility.

## CRITICAL - ALWAYS DO

- Version every canonical `/api/{api_version}/...` route. Use the exhaustive unversioned exceptions from PART 14 only; route names are lowercase, plural nouns, hyphenated, and have no trailing slash.
- Define each route once with method, auth, visibility, request/response model, operation ID, and primary fields. Generate or verify every public representation from that contract.
- Make every `GET` route accept `HEAD` with matching status and representation headers, an empty body, and no state change; list `HEAD` in `Allow` and CORS methods. WebSocket upgrade is the documented exception.
- Keep route aliases on the same handler. Remove old route trees after migration and test alias parity for status, headers, and body.
- Follow content negotiation exactly: explicit supported `Accept` media types with positive quality take precedence; API routes default to JSON, and recognized non-interactive HTTP tools get text only when no explicit choice applies.
- Use the canonical JSON success/error envelopes and pagination contract unless a route is explicitly protocol-specific. Preserve bare health JSON, GraphQL, MCP, binary, and compatibility response contracts.
- Keep REST, OpenAPI/Swagger, GraphQL, MCP, text output, and route documentation synchronized. GraphQL exposes public reads only and never mutates state.
- Keep health routes `/server/healthz`, `/api/{api_version}/server/healthz`, and `/api/healthz` aligned to one shared result. Health JSON is bare; public fields follow the canonical order, expose only safe values, and use the fixed health/status vocabulary.
- Default list pagination to `page` and `limit` with a maximum of 250 unless a route specifies a stricter limit. Use the canonical `pagination` keys `page`, `limit`, `total`, and `pages`.
- Implement external compatibility only for the explicitly requested routes/selectors. Match the target wire format while using this project's services, token system, limits, validation, logging, and audit.
- Support HTTP-01, TLS-ALPN-01, and DNS-01 with the existing HTTP/HTTPS listeners. Keep DNS credentials encrypted in `secrets.yml`; never log or return them.
- Validate certificates against the resolved FQDN. Search certificate locations in PART 15 order; app-managed Let's Encrypt certs renew at 30 days remaining, system-managed certs are not renewed by the app, and local certs are manual.

## Key Rules

- Health status `unavailable` is degraded, not unhealthy; a missing Tor/I2P provider is disabled. An unavailable overlay cannot be reported as healthy overall.
- API success uses `{ "ok": true, "data": ... }`; errors use `{ "ok": false, "error": "CODE", "message": "...", "details": ... }`. Do not add a body `status` field. GraphQL execution errors use GraphQL's native response map; compatibility endpoints use the target's native body.
- OpenAPI operation IDs are unique and drive predictable GraphQL public-read fields. Binary, internal, service-authenticated, authenticated, personalized, and state-changing reads are not GraphQL fields.
- HTTPS starts only when configured or selected by the port form. If no valid certificate exists and Let's Encrypt is disabled, HTTPS startup fails closed.
- Stable versions use SemVer without a leading `v` in the version string. CI derives versions from tags or the short commit; local builds follow PART 13's source order.

For complete details, see AI.md PART 13, 14, 15.
