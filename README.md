# ViewThen

ViewThen (`viewthen.com`) is an open-source, self-hostable web application for following and organizing YouTube channel updates on your own terms, licensed under the GNU Affero General Public License v3.0 ([LICENSE](LICENSE)).

> **Disclaimer:** ViewThen is an independent project and is not affiliated with, endorsed by, or sponsored by YouTube or Google.

## Architecture Overview

ViewThen ships as a single Go binary (`cmd/viewthen`) with four subcommands:

- `viewthen serve` — Starts the HTTP server (including `GET /healthz` health checks, graceful shutdown, and secure request/response timeouts).
- `viewthen worker` — Runs the background channel ingestion worker (`YOUTUBE_API_KEY`, backfill/channel limits, and daily quota enforcement).
- `viewthen digest` — Sends scheduled email digests via SMTP (`MAIL_PROVIDER=smtp`) or Amazon SES (`MAIL_PROVIDER=ses`).
- `viewthen prewarm` — Prewarms channel metadata and feeds within configured API quota budgets.

Configuration is loaded from OS environment variables with an optional `.env` file fallback (OS environment variables always take precedence). See [`.env.example`](.env.example) for the full list of supported variables.

## Quickstart (Docker Compose)

1. Copy the example environment file and customize values as needed:

   ```sh
   cp .env.example .env
   ```

2. Start PostgreSQL, Mailpit (local SMTP testing UI on port `8025`), and the `app` service:

   ```sh
   docker compose up --build
   ```

3. Verify the server health endpoint:

   ```sh
   curl http://localhost:8080/healthz
   ```

## Self-Hosted Setup (`SELF_HOSTED=true`)

To run your own ViewThen instance:

1. Set `SELF_HOSTED=true` in your environment or `.env` file.
2. Configure `APP_BASE_URL` to your public HTTPS URL (for example, `https://viewthen.example.com`). When `APP_BASE_URL` uses `https://`, secure cookies (`CookieSecure`) are enabled automatically.
3. Set a strong random `SESSION_SECRET`, a PostgreSQL `DATABASE_URL`, and your `YOUTUBE_API_KEY`.
4. Configure outbound email using either:
   - `MAIL_PROVIDER=smtp` with `MAIL_FROM`, `SMTP_HOST`, `SMTP_PORT`, `SMTP_USER`, and `SMTP_PASS`, or
   - `MAIL_PROVIDER=ses` with `MAIL_FROM` and `AWS_REGION`.
5. Optionally place Caddy in front of the `app` service using [`Caddyfile.example`](Caddyfile.example) as a starting point for automatic TLS and security headers.

## Development

Run the test suite and static checks locally (Go 1.24+):

```sh
go test -race -v ./...
go vet ./...
go build ./cmd/viewthen
```
