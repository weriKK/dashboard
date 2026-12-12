# My Personal Browser Home Page

## What / Who / In-Out

**What.** A personal browser home page: one dashboard that aggregates the
news sites I care about (gaming, tech, dev) and ranks them by my reading
history instead of showing a fixed, chronological list.

**Who.** One user — me — plus the CI/ops pipeline that builds, publishes,
and deploys it. Access is passkey-only (WebAuthn); there are no other
accounts and no guest mode.

**In → Out.**
- **Inputs:** `config.yaml` (feed sources, refresh interval, WebAuthn
  origins), the RSS feeds fetched on a timer, and click feedback posted
  from the dashboard.
- **Transformation:** feeds are cached and scored by token weights derived
  from clicks (with hourly decay and age-based pruning); state lives in
  SQLite under `data/`.
- **Outputs:** the dashboard page and JSON API (`/api/dashboard`,
  `/api/feedback`, admin endpoints) served by the `dashboard-backend`
  container on port 8080; `config.yaml` is rewritten when feeds are edited
  in the admin console.

## Operations

### Authentication

Access is passkey-only (WebAuthn) — there are no passwords. The first passkey is
provisioned via the offline admin CLI (see below); once passkeys are enrolled,
enrollment never reopens automatically.

### First-time enrollment / account recovery

The admin CLI runs against the auth store without starting the server:

```
docker exec dashboard-backend ./dashboard-backend admin init    # first passkey; issues a single-use enrollment token (valid 5 min)
docker exec dashboard-backend ./dashboard-backend admin reset   # wipes all passkeys/sessions, issues a fresh enrollment token
```

### Configuration

`config.yaml` lives next to `deploy.sh` on the host and is gitignored (it may
contain secrets). Start from `config.example.yaml`. Every scheme://host the
dashboard is reachable on must be listed in `server.rpOrigins`, or WebAuthn
ceremonies fail:

```yaml
server:
  port: 8080
  rpOrigins:
    - https://werik.com
    - http://localhost:8080
```

### Deployment

`./deploy.sh <build_number>` (e.g. `./deploy.sh 3`) deploys a release on the
host:

1. Validates the build number and requires `config.yaml` in the current directory.
2. Pulls `kovadocker/dashboard-backend:<build_number>` (published by the CI
   workflow in `.github/workflows/`).
3. Creates `./data/` if missing (SQLite database + auth store volume).
4. Starts/replaces the `dashboard-backend` container via `docker compose`,
   binding `127.0.0.1:8080:8080` only (the host reverse proxy forwards to it),
   mounting `config.yaml` (read-write — the admin console saves feeds) and
   `data/`, with `DASHBOARD_VERSION=v<build_number>` set for the on-page
   version badge.
5. Smoke-tests `http://127.0.0.1:8080/api/healthz` and fails the deploy if
   the health endpoint does not answer.

The CI workflow pipes this script over ssh (`bash -s <build_number>`), so the
working directory on the host is the deploy user's **login directory**, not
the repository directory. `config.yaml` and `data/` must therefore live in
that directory for both manual runs and workflow deploys.

Local development uses the `Makefile`: `make` / `make build` runs the test
suite and builds the image, `make test` / `make vet` / `make fmt` run the
Go checks directly, and `make run` runs the container detached on port 8080.

### Backups

`data/auth.db` holds passkeys + sessions — losing it means every user must
re-enroll. `data/ml_preferences.db` holds click/ML data (nice-to-have). The
image ships no `sqlite3` CLI, so the safe backup is a file copy with the
container stopped (host layout from `deploy.sh`: `data/` sits next to
`deploy.sh` and is bind-mounted into the container):

```
docker stop dashboard-backend && cp -a data data.bak-$(date +%F) && docker start dashboard-backend
```

