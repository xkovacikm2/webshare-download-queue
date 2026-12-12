# Webshare Download Queue

A password-protected queue for anonymous Webshare and Hellspy downloads with SFTP delivery. Paste a Webshare file URL (`https://webshare.cz/#/file/<ident>/<name>`) or a public Hellspy video URL (`https://hellspy.to/video/<hash>/<id>`). The Go server embeds the Lit browser UI, stores queue state in PostgreSQL, stages files on a persistent local volume, and runs at most two downloads at once.

The queue looks up the original filename and size at submission. When a worker claims the job, it parses the stored URL and resolves a fresh download link for each attempt; signed links are not stored. To support another site, implement [`source.Strategy`](./server/internal/source/source.go) (parse the file identifier, look up metadata, resolve a trusted link) and register its hostname in [`registeredSources`](./server/cmd/webshare-download-queue/main.go). No API, queue, or UI changes are needed.

Use **Clear all** in the **Completed** header to remove all completed entries from the queue history. Delivered files stay on the SFTP server, and other transfers are unchanged.

## Run locally

The recommended environment is the included VS Code dev container. It provides PostgreSQL and SFTP services; its application-only credentials are for development.

```sh
cd web && npm ci && npm run build
cd ../server && go run ./cmd/webshare-download-queue migrate
go run ./cmd/webshare-download-queue serve
```

Open `http://localhost:8080`. `APP_PASSWORD`, `DATABASE_URL`, `SFTP_HOST`, `SFTP_USERNAME`, and `SFTP_PASSWORD` are required. `SFTP_PORT` defaults to `22`; `STAGING_DIR` defaults to `/data/staging`; `MAX_PARALLEL_DOWNLOADS` accepts `1` or `2` and defaults to `2`. `WEBSHARE_BASE_URL` defaults to `https://webshare.cz`. Configure `TRUSTED_PROXIES` as a comma-separated list of trusted proxy CIDRs if the application is behind a TLS-terminating proxy; forwarded protocol headers from other clients are ignored.

The SFTP server host key is not verified, by design. Only use this with a trusted network and server: a man-in-the-middle could capture the SFTP credentials. Files are never resumed, and the staging directory must be persistent and writable by the non-root application user.

## Tests

```sh
cd web && npm ci && npm test && npm run typecheck && npm run build
cd ../server && go test ./... && go vet ./...
cd ../e2e && npm ci && npx playwright install chromium && npm test
```

Set `TEST_DATABASE_URL` for PostgreSQL integration tests. End-to-end tests require a **disposable** PostgreSQL database (`E2E_DATABASE_URL` or `TEST_DATABASE_URL`); they create and drop a uniquely named database schema, launch loopback-only fake Webshare and SFTP services, build and run the real app binary, and verify the browser flow, bounded workers, retries, and SFTP delivery. The retry-round test uses the production backoff schedule and takes several minutes. To run the browser flow against a real, small, publicly available file instead, set `E2E_LIVE_URL` to its complete Webshare or Hellspy page URL. Delivery still uses the local SFTP fixture; the retry-round test is skipped in live mode.

## Container and Helm

The image is `hocikto19/webshare-download-queue:latest`. PostgreSQL migrations run in a Helm init container. Staging uses a dedicated persistent volume, and the app uses a `Recreate` deployment strategy to avoid two pods sharing the staging volume. Set real `APP_PASSWORD`, `SFTP_PASSWORD`, SFTP host/user, hostname, and any trusted-proxy CIDRs in the gitignored `kovkotop-values.yaml`; never commit that overlay.

The chart defaults to **bundled PostgreSQL**. For this mode, set `postgresql.auth.password` to a URL-safe password (for example, generate one with `openssl rand -hex 24`).

For **external PostgreSQL**, create a dedicated login role and database owned by that role. Allow connections from the pods to the server, then merge these keys into your private values (keep the other `secretEnv` entries):

```yaml
postgresql:
  enabled: false
secretEnv:
  DATABASE_URL: "postgresql://ROLE:PASSWORD@DB_HOST:5432/DB_NAME?sslmode=verify-full"
```

Use the database hostname reachable **from the pods**, not `localhost` or a workstation SSH alias. Percent-encode URL credentials if they contain reserved characters. Use `verify-full` with a trusted CA and matching hostname; `require` encrypts the connection but does not verify the server's identity. Both the migration and app containers read the URL from the release Secret. No PostgreSQL StatefulSet, Service, or database volume is provisioned in this mode. Switching modes does **not** copy existing queue data: stop writes and back up/restore the bundled database before upgrading an existing release.

The chart defaults to HTTPS plus an HTTP-to-HTTPS redirect; the production overlay uses HTTP-only ingress for TLS terminated upstream. The app launcher WebEndpoint URL remains HTTPS. See [the chart values](./helm/webshare-download-queue/values.yaml) and [the implementation plan](./plan.md).

CI checks Go, the frontend, and Playwright, and publishes the image after a successful `Tests` workflow on `main`. Configure repository secret `DOCKER_PAT` with a Docker Hub token for `hocikto19`. The first image is published by a successful `Tests` run after these workflows are merged to `main`.
