# Configuration model update

## P1 — Required implementation

1. Move configuration reads, startup peeks, watching, and backup handling to `server.d/`; retain the specified one-time `yaml.d/` upgrade behavior.
2. Keep `server.yml` as the base and stop partitioning settings into generated area files.
3. Apply SMTP, branding, database/cache, and I2P environment variables only when creating the initial configuration; persist seeded credentials only in `secrets.yml`.
4. Update configuration documentation, rule summaries, and integration fixtures to describe and exercise the new behavior.
5. Run the prescribed test and lint gates, review the diff, and commit the completed update.
