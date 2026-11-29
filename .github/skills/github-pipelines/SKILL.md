---
name: github-pipelines
description: 'Use when creating or aligning GitHub Actions CI/CD for an app in the personal repos: security scan, lint/code quality, tests, and a Docker Hub image build after a PR is merged to main. Detects the stack (Go, Rails, Node/Vite, Go + web + Playwright e2e), copies the matching templates, adapts them, validates them with actionlint, and adds dependabot.'
user-invocable: true
argument-hint: '[path to the app repo, default: current directory]'
---

# GitHub Pipelines (scan, lint, test, docker)

Standardize each app on the same four workflows plus Dependabot, adapting the templates to
the app's stack, layout, and test requirements.

## The pattern

| File | Workflow `name:` | Triggers | Purpose |
| --- | --- | --- | --- |
| `.github/workflows/scan.yml` | `Security Scan` | `pull_request`, `push` to `main` | dependency + static security scan, one `scan_<area>` job per ecosystem |
| `.github/workflows/lint.yml` | `Lint` | `pull_request`, `push` to `main` | code quality: linter + typecheck |
| `.github/workflows/test.yml` | `Tests` | `pull_request`, `push` to `main` | unit/integration tests, frontend tests + build, e2e / system tests |
| `.github/workflows/docker.yml` | `Docker` | `workflow_run` of `Tests`, completed, branch `main` | build and push the image to Docker Hub, only when `Tests` succeeded |
| `.github/dependabot.yml` | n/a | weekly | one entry per ecosystem + `github-actions` |

Shared conventions:

- Top-level `permissions: contents: read` in every workflow.
- `runs-on: ubuntu-latest`; first step is always `Checkout code` (`actions/checkout`).
- Step names are sentence-style: `Set up Go`, `Set up Node`, `Set up Ruby`, `Install dependencies`.
- Parallel jobs per concern instead of one long job: `scan_go` / `scan_web` / `scan_ruby` / `scan_js`,
  `lint-go` / `lint-ts` / `lint`, `go-test` / `web-test` / `e2e` / `test` / `system-test`, `docker-publish`.
  Job ids are what branch-protection required checks refer to; do not rename them casually.
- Toolchain versions come from the repo (`go-version-file: go.mod`, `.ruby-version` via `ruby/setup-ruby`),
  Node is `lts/*`. Dependency caches via the setup action (`cache: npm`, `bundler-cache: true`).
- Postgres is a `services:` container (`postgres:16`, user/password `postgres`, `pg_isready` health options),
  never a mocked database. Connection strings go through env vars (`TEST_DATABASE_URL`, `E2E_DATABASE_URL`, `DATABASE_URL`).
- On failure the e2e/system-test job uploads traces or screenshots (`if: failure()`, `if-no-files-found: ignore`).
- Docker Hub user `hocikto19`, token in the repo secret `DOCKER_PAT`, image `hocikto19/<app>:latest`
  (this must equal `image.repository` in the app's Helm values, which deploys with `tag: latest`).
- Docker is **not** built on pull requests. It runs after the merge because the `Tests` workflow runs again on the
  push to `main` and `workflow_run` fires when that run succeeds.

## Procedure

1. **Locate the app.** Use the argument or the current directory. Confirm it is a git repo whose remote is on GitHub
   and that the default branch is `main` (`git remote -v`, `git branch -a`). Stop and ask if not.
2. **Detect the stack** and note where each manifest lives:
   - `go.mod` (root or `server/`), `web/package.json` (frontend, often `go:embed`ded), `e2e/package.json` (Playwright)
   - `Gemfile` + `bin/brakeman`, `bin/bundler-audit`, `bin/rubocop`, `bin/importmap` (Rails)
   - root `package.json` only (standalone Vite/Lit app, templates in `templates/node/`)
   - `Dockerfile` location(s); the database the tests need; the test, lint and typecheck commands the repo really has
     (`package.json` scripts, `Taskfile.yml`, README). Never invent a script the app does not define.
3. **Take stock of what already exists** in `.github/workflows/`. Keep working jobs where practical and avoid
   duplicate checks. If replacing a combined workflow with split workflows, remove or update the old workflow
   only after confirming the new workflows cover its checks. Tell the user before deleting or overwriting anything.
4. **Pick the image name**: read `image.repository` from the Helm values (`helm/*/values.yaml`, `*-values.yaml`).
   If there is none, use `hocikto19/<repo-name>` and say so.
5. **Copy the templates** from this skill's `templates/` folder into `.github/workflows/`:
   - Go (+ web + e2e): `templates/go/{scan,lint,test}.yml`
   - Rails: `templates/rails/{scan,lint,test}.yml`
   - Standalone Node: `templates/node/{scan,lint,test}.yml`
   - Always: `templates/docker.yml` (replace `<APP>`), `templates/dependabot.yml` -> `.github/dependabot.yml`
6. **Adapt** (see "Adapting the templates"). Delete the optional jobs the app does not have, replace `<APP_SLUG>`
   and `<APP>`, trim dependabot to the ecosystems that exist.
7. **Validate.** Run `actionlint` on the new files (if missing, download the release binary from
   `https://github.com/rhysd/actionlint/releases` to `/tmp`; do not add it to the repo). Also run the commands the
   workflows run (typecheck, unit tests, lint) locally where feasible to prove the steps would pass.
   Check that every `working-directory`, `cache-dependency-path` and script name exists.
8. **Report** the files created/changed/removed and the manual steps below. Do not commit or push unless asked.

### Manual steps to hand to the user

- Repo secret `DOCKER_PAT` (Docker Hub access token for `hocikto19`) must exist, or `docker-publish` fails on login.
- Docker publishing only starts once `docker.yml` is on `main` (`workflow_run` uses the workflow file from the default
  branch), so the first image is built by the run of `Tests` after the PR that adds the pipelines is merged.
- Only `Tests` gates the image. To also gate on scan and lint, make `Security Scan`, `Lint` and `Tests` required status
  checks in branch protection for `main` (job ids such as `scan_go`, `lint-go`, `go-test`).

## Adapting the templates

### Go (`templates/go/`)
- Layout defaults to root `go.mod`, frontend in `web/`, Playwright in `e2e/`. For a subfolder module, set
  `go-version-file`, `cache-dependency-path` and `working-directory` on Go steps to the module's actual path;
  point Dependabot's `gomod` entry at that directory.
- **`go:embed` frontend**: Go packages do not compile until `web/dist` exists. Lint therefore builds the frontend first
  (`npm ci && npm run build` in `web`) before commands that load packages containing embedded assets. Scope Go
  commands to packages that do not need generated assets, or build the frontend first. If there is no embed, drop
  the Node steps from `lint-go` and use `./...` everywhere.
- Lint: `golangci-lint` v2 via `go run ...@latest` (or `go install` then run). Its default set includes `govet`;
  add a separate `go vet ./...` only if the project requires it. Use the repository's existing golangci-lint config.
- Frontend lint should use the project's actual typecheck/lint script. Frontend tests are commonly `npm test`
  followed by `npm run build`; verify available scripts before using them.
- Scan: `govulncheck` for Go, `npm audit --omit=dev --audit-level=moderate` for the frontend (prod deps, moderate+).
- Test database env var names are app-specific (`TEST_DATABASE_URL`, `E2E_DATABASE_URL`,
  `MIGRATION_TEST_DATABASE_URL`); use the ones the app's tests read. Remove the `services:` block when no DB is needed.
  Add `GOFLAGS: -mod=mod` only if required by the project's module configuration.
- e2e: the template relies on Playwright's `webServer` config to start the app. If the suite expects an already running
  server, add the app's required secret, database, SMTP and other environment variables, then a step
  `go run ./cmd/<app> serve >/tmp/<app>.log 2>&1 &` followed by
  `curl --retry 30 --retry-connrefused --retry-delay 1 -fsS http://localhost:8080/up`, then `npx playwright test`.
  Add any required supporting services under `services:` next to Postgres.

### Rails (`templates/rails/`)
- Uses the generated binstubs. `scan_js` only if the app uses importmap; drop `system-test` if there are no system tests.
- `apt-get install libpq-dev` (add `libvips` for Active Storage variants). Redis/Valkey is commented out in the Rails
  default; add a `services:` entry and `REDIS_URL` only if the app uses it. `RAILS_MASTER_KEY` is only needed when tests
  read encrypted credentials.
- The RuboCop cache step is part of the pattern, keep it.

### Standalone Node / Vite (`templates/node/`)
- Root-level `package.json`. Lint is commonly `npx tsc --noEmit`; test is commonly `npm test` then `npm run build`.
  Check the app's scripts and use its defined `typecheck` script when available.
- For a nested project add `working-directory` and a matching `cache-dependency-path`.

### Docker (`templates/docker.yml`)
- Keep `workflows: [ "Tests" ]` identical to the `name:` in `test.yml`; a rename silently disables publishing.
- Checkout uses
  `ref: ${{ github.event.workflow_run.head_sha }}` so the image is built from the exact commit that passed `Tests`
  (default checkout would build the newest `main` commit).
- Monorepo or several images: one job per image with the corresponding `context`, `file` and image tag.
- Optional immutable tags: add `docker/metadata-action` with
  `tags: |` `type=sha,prefix=sha-` and `type=raw,value=latest,enable={{is_default_branch}}`, then pass
  `tags: ${{ steps.meta.outputs.tags }}` and `labels: ${{ steps.meta.outputs.labels }}` to `build-push-action`.
- Optional PR build check: add a job on `pull_request` that runs the same buildx +
  `build-push-action` with `push: false`, and no login step.

### Dependabot (`templates/dependabot.yml`)
- Weekly, `open-pull-requests-limit: 10`. The ecosystem must match the stack and `directory` must hold the manifest.
  Remove entries for ecosystems the app no longer uses; do not carry over stale entries.
- Always keep `github-actions`; it keeps the pinned action majors below current.

## Action versions (verified against the latest releases)

`actions/checkout@v7`, `actions/setup-go@v7`, `actions/setup-node@v7`, `actions/cache@v6`,
`actions/upload-artifact@v7`, `ruby/setup-ruby@v1`, `docker/setup-buildx-action@v4`, `docker/login-action@v4`,
`docker/build-push-action@v7`, `docker/metadata-action@v6`. When updating existing workflows, check for newer
compatible major versions. Recheck with
`curl -s https://api.github.com/repos/<owner>/<repo>/releases/latest` if the table looks stale.

## Done checklist

- [ ] `scan.yml`, `lint.yml`, `test.yml`, `docker.yml`, `.github/dependabot.yml` exist and match the stack
- [ ] No leftover optional jobs, `<APP>` or `<APP_SLUG>` placeholders, or duplicate combined `ci.yml`
- [ ] Workflow name `Tests` equals the `workflows:` entry in `docker.yml`
- [ ] Image tag equals the Helm `image.repository`
- [ ] `actionlint` is clean; the underlying commands pass locally
- [ ] User told about `DOCKER_PAT`, the first-run behaviour and optional required checks
