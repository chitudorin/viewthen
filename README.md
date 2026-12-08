# ViewThen

ViewThen (`viewthen.com`) is an open-source, self-hostable web application for following and organizing YouTube channel updates on your own terms, licensed under the GNU Affero General Public License v3.0 ([LICENSE](LICENSE)).

https://github.com/user-attachments/assets/9aa54282-a1d8-4188-8463-c8aed9e603a6

> **Disclaimer:** ViewThen is an independent project and is not affiliated with, endorsed by, or sponsored by YouTube or Google.

## Architecture Overview

ViewThen ships as a single Go binary (`cmd/viewthen`) with four subcommands:

- `viewthen serve` — Starts the HTTP server (including `GET /healthz` health checks, graceful shutdown, and secure request/response timeouts).
- `viewthen worker` — Runs the background channel ingestion worker (`YOUTUBE_API_KEY`, backfill/channel limits, and daily quota enforcement).
- `viewthen digest` — Sends scheduled email digests via SMTP (`MAIL_PROVIDER=smtp`) or Amazon SES (`MAIL_PROVIDER=ses`).
- `viewthen prewarm` — Prewarms channel metadata and feeds within configured API quota budgets.

Configuration is loaded from OS environment variables with an optional `.env` file fallback (OS environment variables always take precedence). See [`.env.example`](.env.example) for the full list of supported variables.

## Quickstart (Docker Compose)

1. Copy the example environment file and configure local settings:

   ```sh
   cp .env.example .env
   ```

   Edit `.env` to:
   - Replace `SESSION_SECRET` with a random 32+ character value (for example, `openssl rand -hex 32`).
   - Set `DEV_LOGIN=true` for local passwordless sign-in at `/auth/dev-login` (or configure `GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`).
   - Add your `YOUTUBE_API_KEY` (required for `worker` and `prewarm`).

2. Start PostgreSQL, Mailpit (local SMTP testing UI on port `8025`), and the `app`, `worker`, and `digest` services:

   ```sh
   docker compose up --build
   ```

   If you do not have a `YOUTUBE_API_KEY` yet and only want to run the web app locally, start without the ingestion worker:

   ```sh
   docker compose up --build postgres mailpit app digest
   ```

3. Verify the server health endpoint and open the app at `http://localhost:8080`:

   ```sh
   curl http://127.0.0.1:8080/healthz
   ```

4. Optionally seed curated classic channels for the landing and `/era/{year}` pages (requires `YOUTUBE_API_KEY`):

   ```sh
   docker compose run --rm app prewarm
   ```

## Self-Hosted Setup

To run your own public or private ViewThen instance:

1. Configure `APP_BASE_URL` to your public HTTPS URL (for example, `https://viewthen.example.com`). When `APP_BASE_URL` uses `https://`, secure cookies (`CookieSecure`) are enabled automatically.
2. Set a strong random `SESSION_SECRET` (at least 32 characters), a PostgreSQL `DATABASE_URL`, and your `YOUTUBE_API_KEY`.
3. Configure Google OAuth (`GOOGLE_CLIENT_ID` and `GOOGLE_CLIENT_SECRET`) with `<APP_BASE_URL>/auth/google/callback` as the authorized redirect URI. Leave `DEV_LOGIN=false` (passwordless `/auth/dev-login` is restricted to loopback `APP_BASE_URL` hosts).
4. Optionally set `MAX_USER_CHANNELS` (defaults to `0`, unlimited) to cap subscribed channels per user.
5. Configure outbound email using either:
   - `MAIL_PROVIDER=smtp` with `MAIL_FROM`, `SMTP_HOST`, `SMTP_PORT`, `SMTP_USER`, and `SMTP_PASS`, or
   - `MAIL_PROVIDER=ses` with `MAIL_FROM` and `AWS_REGION`.
6. Optionally run `viewthen prewarm` once to populate the curated classic channel catalog for the landing and `/era/{year}` pages.
7. Optionally place Caddy in front of the `app` service using [`Caddyfile.example`](Caddyfile.example) as a starting point for automatic TLS and security headers.

## Extending ViewThen (`app` Package)

Downstream deployments can import `github.com/chitudorin/viewthen/app` and call `app.RunCLI` with custom `app.Hooks` to supply custom per-user `Policy` entitlements, database migrations, `/settings` panels, and authenticated or webhook HTTP routes without forking the core.

## Development

Run the test suite and static checks locally (Go 1.25+, PostgreSQL 16+, and Mailpit for full integration tests):

```sh
TEST_DATABASE_URL=postgres://viewthen:viewthen@127.0.0.1:5432/viewthen_test?sslmode=disable \
  go test -race -p 1 -v ./...
go vet ./...
go build ./cmd/viewthen
```
