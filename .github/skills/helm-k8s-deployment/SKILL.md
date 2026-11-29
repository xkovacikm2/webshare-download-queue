---
name: helm-k8s-deployment
description: 'Use when creating, aligning, or reviewing a Helm chart that deploys one of the personal apps to the kovko.top microk8s cluster: Deployment + Service, Traefik IngressRoutes with an HTTP-only mode or HTTPS with HTTP->HTTPS redirect (cert-manager), a WebEndpoint custom resource (apps.kovko.top) that registers user-facing apps in the app launcher, optional bundled PostgreSQL with migrations, and a gitignored kovkotop-values.yaml for secrets. Infers whether the app is a web app/frontend or a backend API, scaffolds from a tested skeleton, and verifies both ingress modes with helm lint/template and kubeconform.'
user-invocable: true
argument-hint: '[path to the app repo, default: current directory]'
---

# Helm Deployment for kovko.top (Traefik + cert-manager + WebEndpoint)

Produces `<repo>/helm/<chart>/` for the app the skill is invoked on.
Paths below use `SKILL=~/.github/skills/helm-k8s-deployment`.

| Piece | Where |
|---|---|
| Skeleton chart (`#@if` directives + `__PLACEHOLDERS__`, not renderable as-is) | `assets/chart/` |
| Production values template (secrets, gitignored) | `assets/kovkotop-values.yaml` |
| Scaffolder | `scripts/new_chart.py` |
| Verifier (both ingress modes, WebEndpoint, wiring, schemas) | `scripts/verify_chart.py` |
| WebEndpoint JSON schema for kubeconform (from the CRD) | `assets/schemas/apps.kovko.top/` |

## Platform

| Concern | Value |
|---|---|
| Cluster | microk8s, storage class `microk8s-hostpath` |
| Ingress | Traefik CRDs `traefik.io/v1alpha1` `IngressRoute` / `Middleware`, entry points `web` (80) and `websecure` (443) |
| Certificates | cert-manager `cert-manager.io/v1` `Certificate`, ClusterIssuer `letsencrypt-prod` (ACME HTTP-01 via `ingressClassName: traefik`) |
| Public DNS | `*.kovko.top` behind Cloudflare, which terminates TLS -> production uses **`httpOnly: true`**, but WebEndpoint URLs are `https://` |
| Launcher | The app launcher lists the cluster-scoped `webendpoints.apps.kovko.top` resources (v1alpha1, short name `wep`) and shows each as a tile: name, description, link (`url`) and `<img src>` (`icon`) |
| Images | `hocikto19/<app>:latest`, `pullPolicy: Always` (CI pushes `latest` to Docker Hub) |

## Hard rules

1. **Exactly two ingress modes, one switch: `ingress.httpOnly`.** Never add a second boolean such as `tls.enabled`.
   - `true`: one IngressRoute `<fullname>` on `web`. No Middleware, no Certificate, no TLS.
   - `false` (chart default): Certificate `<fullname>-tls` (skipped if `ingress.tls.secretName` is set),
     Middleware `<fullname>-redirect-https` (`redirectScheme: https, permanent: true`),
     IngressRoute `<fullname>-http-redirect` on `web` with that middleware, and IngressRoute `<fullname>-https`
     on `websecure` with `tls.secretName`. Both routes use the same `match`.
2. **WebEndpoint for every user-facing app (full-stack apps and frontends), never for backend APIs.**
   All four spec fields (`name`, `description`, `url`, `icon`) are required by the CRD (`minLength: 1`).
   `icon` must be an absolute image URL because the launcher renders `<img src>`. Icon names like `mdi:...` won't work.
3. **Backend APIs claim only a path:** `Host(...) && PathPrefix(...)` on the frontend's host. `ingress.pathPrefix` is `required`.
4. **Every resource name is release-scoped** (`<fullname>-...`, truncated to 63). WebEndpoint is cluster-scoped, so its
   name `<fullname>-webendpoint` must be unique across namespaces.
5. **Secrets only through the chart Secret, with values from the gitignored `kovkotop-values.yaml`.** Never commit real
   values, never copy them out of existing values files, and never print them.
6. **Helpers must not leak whitespace:** `{{- define "x" -}}`, and use `{{-` inside helpers. Values are `quote`d.

## Infer the app type

Work out the type from the repository the skill is invoked on. Ask the user only when the signals conflict, or when an
API's frontend host can't be found.

| Type | Signals in the repo | Scaffold flags | WebEndpoint | Route |
|---|---|---|---|---|
| Full-stack web | A server (Go, Rails, Node, ...) that serves HTML pages or bundles its own UI assets (templates/views, embedded `dist/`, a web build step in the Dockerfile) | `--type web` | yes | `Host(app.kovko.top)` |
| Frontend | Only a static SPA: a Vite/Lit/React build copied into an nginx (or similar) image, no server code of its own, and a backend URL taken from env or proxied by nginx | `--type web --port <nginx listen port>` | yes | `Host(app.kovko.top)` |
| Backend API | Serves only JSON/HTTP endpoints (no HTML, no static assets), with routes grouped under one prefix, and is used by a separate frontend | `--type api --host <frontend host> --path-prefix <route prefix>` | **no** | `Host(...) && PathPrefix(...)` |

Add `--postgres` when the app uses PostgreSQL. Signs: a Postgres driver in the dependencies (`pgx`, `lib/pq`, `pg`,
`adapter: postgresql`), migration files, or it reads `DATABASE_URL` / `POSTGRES_*`.
For an API, take the path prefix from its router (the common route group) and the host from the frontend it serves.

## Workflow

1. **Inspect the app** (don't guess), and infer its type as described above:
   - Listening port: `Dockerfile` `EXPOSE`, the server's listen address, or nginx `listen`.
   - Health path: `/health`, `/up`, `/healthz`, or `/` for static frontends.
   - Env vars the app reads: grep `os.Getenv`, `ENV[`, `process.env`, entrypoint `envsubst`. Split them into
     non-secret vars (`env`) and secrets (`secretEnv`).
   - Database: Postgres? Migration command? (`/app migrate`, `bin/rails db:prepare`). Does the driver need `sslmode=disable`?
   - Image name pushed by CI (`.github/workflows/*`), usually `hocikto19/<repo>`.
   - Frontends: which backend URL env they need, and whether nginx proxies it.
   - Does the app serve `/icon.png`? If not, set `webEndpoint.icon` explicitly.
2. **Scaffold** (refuses to overwrite an existing chart, and keeps an existing env file):
   ```bash
   python3 $SKILL/scripts/new_chart.py --repo . --name <chart> --type web|api [--postgres] \
     --port 8080 --health-path /health [--image hocikto19/<chart>] [--host <chart>.kovko.top] \
     [--path-prefix /api] --display-name "Tile Name" --description "One-line description"
   ```
   `--type web` requires `--display-name` and `--description`. The scaffolder also creates `kovkotop-values.yaml` and adds it to `.gitignore`.
3. **Customize** `values.yaml` (non-secret defaults only) and `kovkotop-values.yaml` (production hostname, env,
   secrets, `postgresql.auth.password` from `openssl rand -hex 24`). Add any add-ons from the section below.
4. **Verify.** This must pass with 0 failures:
   ```bash
   python3 $SKILL/scripts/verify_chart.py helm/<chart> [--api] --set postgresql.auth.password=x [--set secretEnv.KEY=x]
   python3 $SKILL/scripts/verify_chart.py helm/<chart> [--api] -f kovkotop-values.yaml   # production overlay
   ```
5. **Deploy** with release name = chart name, so resources are named `<chart>`, `<chart>-https`, ...:
   ```bash
   helm upgrade --install <chart> ./helm/<chart> -f kovkotop-values.yaml [-n <ns> --create-namespace]
   kubectl get ingressroute,middleware,certificate,deploy,svc -l app.kubernetes.io/instance=<chart> [-n <ns>]
   kubectl get wep            # cluster-scoped; the app should appear in the launcher
   ```

## Values contract

| Key | Meaning |
|---|---|
| `image.repository/tag/pullPolicy` | `hocikto19/<chart>` / `latest` / `Always` |
| `containerPort`, `service.port` | container port (named `http`) and Service port |
| `command`, `args` | optional overrides of the image entrypoint |
| `env` | non-secret vars -> ConfigMap `<fullname>` (`envFrom`) |
| `secretEnv` | secret vars -> Secret `<fullname>` (`secretKeyRef` per key, each value `required`) |
| `livenessProbe`, `readinessProbe` | `httpGet` on port `http` |
| `resources`, `podSecurityContext`, `securityContext`, `nodeSelector`, `tolerations`, `affinity` | standard |
| `migrate.enabled/command` | (postgres) init container after `wait-for-postgres`, same env as the app |
| `postgresql.enabled/image/auth.{database,username,password}/databaseUrlEnv/databaseUrlParams/storage.{size,storageClassName}/resources` | (postgres) StatefulSet `<fullname>-postgresql` + Service. Sets `POSTGRES_HOST/PORT/DB/USER` in the ConfigMap, `POSTGRES_PASSWORD` from the Secret key `postgres-password`, and `DATABASE_URL=postgres://user:$(POSTGRES_PASSWORD)@host:5432/db?params` |
| `ingress.enabled` | `false` renders no IngressRoute/Middleware/Certificate |
| `ingress.httpOnly` | the mode switch (rule 1); default `false`, production `true` |
| `ingress.hostname`, `ingress.pathPrefix` | route `Host`, plus optional `PathPrefix` (required for APIs) |
| `ingress.entryPoints.web/websecure` | Traefik entry point names |
| `ingress.tls.issuer` | ClusterIssuer for the Certificate (`letsencrypt-prod`) |
| `ingress.tls.secretName` | reuse an existing TLS secret instead of issuing a Certificate |
| `ingress.middlewares` | extra Traefik middlewares on the serving route only |
| `webEndpoint.enabled/name/description/url/icon` | (web only) `url` defaults to `https://<hostname><pathPrefix>`, `icon` to `<url>/icon.png` |

Postgres details: `POSTGRES_PASSWORD` is declared before `DATABASE_URL`, because Kubernetes only expands `$(VAR)` for
variables defined earlier. The password must be URL-safe. The app Service selects `app.kubernetes.io/component: web`,
so it never matches the Postgres pods.

## Frontend + backend on one host

- The frontend (`--type web`) owns `Host(x.kovko.top)` and the WebEndpoint. The API (`--type api --host x.kovko.top
  --path-prefix /api`) owns `Host(x.kovko.top) && PathPrefix(/api)`. Traefik's default priority is rule length, so
  the longer API rule wins without setting `priority`.
- HTTPS mode: let the frontend issue the certificate and point the API at it with
  `ingress.tls.secretName: <frontend-fullname>-tls`. Both releases must be in the same namespace, and the frontend
  must be deployed first.
- Pass the backend location to the frontend through `env` (e.g. `BACKEND_URL: https://x.kovko.top/api`, or an
  in-cluster `http://<api-fullname>:<port>` when nginx proxies it). Read the frontend's entrypoint or nginx config for the
  exact variable name, and whether it is required.

## Add-ons (add to the generated chart when needed)

**CronJob reusing the app env** (e.g. a scheduled maintenance command), `templates/cronjob.yaml` with values `cronJob: {enabled, schedule, timeZone, command}`:
```yaml
{{- if .Values.cronJob.enabled }}
apiVersion: batch/v1
kind: CronJob
metadata:
  name: {{ include "<chart>.fullname" . }}-maintenance
  labels:
    {{- include "<chart>.labels" . | nindent 4 }}
spec:
  schedule: {{ .Values.cronJob.schedule | quote }}
  timeZone: {{ .Values.cronJob.timeZone | quote }}
  concurrencyPolicy: Forbid
  jobTemplate:
    spec:
      backoffLimit: 0
      template:
        metadata:
          labels:
            {{- include "<chart>.selectorLabels" . | nindent 12 }}
            app.kubernetes.io/component: maintenance
        spec:
          restartPolicy: Never
          containers:
            - name: maintenance
              image: {{ include "<chart>.image" . | quote }}
              imagePullPolicy: {{ .Values.image.pullPolicy }}
              command: {{ toJson .Values.cronJob.command }}
              {{- with include "<chart>.containerEnv" . | trim }}
              {{- . | nindent 14 }}
              {{- end }}
{{- end }}
```

**Kubernetes API access** (the app reads cluster resources): add a ServiceAccount `<fullname>`, a ClusterRole with
least-privilege rules (e.g. `apiGroups: ["apps.kovko.top"], resources: ["webendpoints"], verbs: ["get","list"]`),
a ClusterRoleBinding, and `serviceAccountName: {{ include "<chart>.fullname" . }}` in the pod spec.

**Hardened security context** (suits static binaries that don't write to disk, e.g. Go):
```yaml
podSecurityContext:
  runAsNonRoot: true
  seccompProfile: {type: RuntimeDefault}
securityContext:
  allowPrivilegeEscalation: false
  readOnlyRootFilesystem: true
  capabilities: {drop: [ALL]}
```
Stock nginx images run as root and write to `/var/cache/nginx` and `/var/run`, so frontends need an unprivileged image
or `emptyDir` mounts before they can use this.

## Pitfalls (don't do these)

- A second mode flag next to `httpOnly` (e.g. `tls.enabled`, `redirectFromWeb`). It creates extra states such as
  "HTTPS without TLS", "HTTPS with no HTTP redirect", or a silent fallback to HTTP only.
- A redirect Middleware on the `web` route in HTTP-only mode. It redirects to an HTTPS route that doesn't exist.
- A `websecure` route without `tls`.
- Helpers without `{{- define ... -}}` trimming. They leak newlines, so env values like a backend URL start with a space.
- Fixed resource names (e.g. a Middleware called `redirect-https`) or an untruncated fullname. These collide across releases.
- Traefik `certResolver`, nginx `Ingress`, or hard-coded entry point names instead of cert-manager `Certificate`,
  Traefik `IngressRoute`, and `ingress.entryPoints`.
- A user-facing app or frontend without a WebEndpoint, or an icon given as a name (`mdi:...`) instead of an image URL.
- Secrets in a tracked file (e.g. `helm/secret.yaml`) instead of the gitignored values file.
- Relying on Helm `required` for lists: it accepts an empty list, so list values such as `migrate.command` need an explicit `fail`.

## Cluster prerequisites (once per cluster)

Traefik and cert-manager with their CRDs, the WebEndpoint CRD `webendpoints.apps.kovko.top` (installed with the
launcher), and the ClusterIssuer (only needed for `httpOnly: false`):
```yaml
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: letsencrypt-prod
spec:
  acme:
    server: https://acme-v02.api.letsencrypt.org/directory
    email: <your-email>
    privateKeySecretRef:
      name: letsencrypt-prod-account-key
    solvers:
      - http01:
          ingress:
            ingressClassName: traefik
```
Don't put a ClusterIssuer in an app chart or app repo: it is cluster-scoped and shared by every app.

## Verifier

`verify_chart.py CHART [--api] [-f values]... [--set k=v]... [--helm BIN] [--kubeconform BIN]` (or `$HELM` / `$KUBECONFORM`).
It runs `helm lint` + `helm template` for four scenarios: `http-only`, `https`, `https-shared-secret` and `ingress-disabled`.
It checks:

- route/Middleware/Certificate counts per mode, and no redirect in HTTP-only
- the redirect is `https` + permanent, with release-scoped Middleware names
- the same match on both entry points
- the TLS secret and Certificate are consistent, and dnsNames cover the route hosts
- routes target the app Service and port
- API routes have a PathPrefix
- WebEndpoint: exactly one for web charts and none for APIs; trimmed non-empty fields; absolute http(s) url and icon
- the Service selects exactly one workload, and its targetPort exists on it
- no surrounding whitespace in env, ConfigMap or Secret values (secret values are never printed)

When kubeconform is found, it also validates every manifest (`-strict`) against the Kubernetes schemas, the bundled
WebEndpoint schema and the datree CRD catalog (Traefik, cert-manager). Requirements: `helm` (v3), Python 3 + PyYAML,
and optionally `kubeconform`. If helm isn't installed, download a release from `https://get.helm.sh/` to a temp dir and pass `--helm`.
