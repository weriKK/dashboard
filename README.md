# My Personal Browser Home Page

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

Local development uses the `Makefile`: `make` / `make build` builds the image,
`make run` runs it detached on port 8080.

### Backups

`data/auth.db` holds passkeys + sessions — losing it means every user must
re-enroll. `data/ml_preferences.db` holds click/ML data (nice-to-have). The
image ships no `sqlite3` CLI, so the safe backup is a file copy with the
container stopped (host layout from `deploy.sh`: `data/` sits next to
`deploy.sh` and is bind-mounted into the container):

```
docker stop dashboard-backend && cp -a data data.bak-$(date +%F) && docker start dashboard-backend
```

