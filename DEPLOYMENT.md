# Deployment Guide

## Requirements

- A server with Docker and Docker Compose installed
- A domain name with an **A record pointing to your server's public IP**
- Ports **80** and **443** open (Caddy uses port 80 for the Let's Encrypt HTTP challenge)

## Deploy

**1. Clone the repo on your server:**

```bash
git clone https://github.com/alipourhabibi/Hades.git
cd Hades
```

**2. Edit `config/prod.yaml`:**

Two fields are required:

```yaml
server:
  registryHost: "yourdomain.com"   # your domain

totp:
  encryptionKey: "<64-char hex>"   # generate: openssl rand -hex 32
```

Everything else in `config/prod.yaml` is pre-configured for the Docker Compose stack (Postgres, Gitaly, MinIO, Redis all use the internal Docker network).

**3. Set your domain and start:**

```bash
DOMAIN=yourdomain.com docker compose up -d
```

That's it. Caddy automatically obtains a TLS certificate from Let's Encrypt on first start.

## What runs

| Service | Role |
|---|---|
| `caddy` | TLS termination, reverse proxy (Let's Encrypt auto-cert) |
| `hades` | Schema registry API (h2c on port 50051, internal) |
| `frontend` | Next.js web UI (port 3000, internal) |
| `postgres` | Metadata storage |
| `gitaly` | Git repository storage |
| `minio` | SDK artifact storage (S3-compatible) |
| `redis` | Cache / rate limiting |
| `migrator` | Runs DB migrations on startup, then exits |

## Optional: seed the well-known modules

A fresh registry has none of the modules people usually depend on, so
`buf dep update` fails on `yourdomain.com/bufbuild/protovalidate`.
`development/seed-well-known.sh` pushes four of them, at pinned commits, as
public modules under orgs of the same names as on buf.build:

| Module | Upstream |
|---|---|
| `googleapis/googleapis` | `buf.build/googleapis/googleapis` |
| `bufbuild/protovalidate` | `buf.build/bufbuild/protovalidate` |
| `envoyproxy/protoc-gen-validate` | `buf.build/envoyproxy/protoc-gen-validate` |
| `grpc/grpc` | `buf.build/grpc/grpc` |

They use the `NONE` lint preset and no breaking check: the files are
upstream's, and grpc's do not even sit in directories that match their
packages.

1. Keep the four org names in `server.reservedOwnerNames` (`config/prod.yaml`
   lists them). Then nobody can register them and publish a fake module under a
   trusted name. A name already taken stays with its holder, so do this before
   you open sign-up.
2. Only a user in `opa.superAdmins` may create a reserved org. Add your
   username there for the seed run, and mint an API token for that account
   with the scopes `module:*` and `org:*`.
3. Run the script on a machine with `buf`, `grpcurl` and network to buf.build:

```bash
HADES_REGISTRY=yourdomain.com HADES_API_TOKEN=<token> \
HADES_DOMAIN=yourdomain.com HADES_PORT=443 HADES_PLAINTEXT=false \
  development/seed-well-known.sh
```

The files come from `buf export` on that machine. The Hades server never
fetches anything. With no network, export the modules elsewhere into
`<dir>/<owner>/<module>/` and set `SEED_SOURCE_DIR=<dir>`; the script then
calls nothing but your registry. The token goes to buf only for your registry
host (`BUF_TOKEN=<token>@<host>`), never to buf.build, and is never printed.

All four upstreams are Apache-2.0. The script adds the licence text when an
export leaves it out. Running it again is safe and makes no new commits.

## Optional: change credentials

Default credentials are set in `docker-compose.yml` via environment variables. Override them with a `.env` file:

```bash
POSTGRES_PASSWORD=strongpassword
MINIO_ROOT_USER=admin
MINIO_ROOT_PASSWORD=strongpassword
```

Update the matching values in `config/prod.yaml` if you change Postgres or MinIO credentials.

## OPA cache and multi-pod deployments

Hades caches per-subject OPA role bindings in the configured cache backend. The production Docker Compose stack uses Redis, which is correct for multi-pod setups.

> **Warning:** If you switch `backends.cache` to `memory`, each pod keeps its own in-process binding cache. Bindings revoked on one pod (e.g., `RemoveOrgMember`) will not propagate to other pods until the TTL expires (default 60s for Redis, 10s for memory). During that window, a removed member may still pass authorization checks on pods they happen to reach. **For any deployment with more than one Hades pod, `backends.cache: redis` is required for timely binding revocation.**

SQLite is single-process by design and pairs naturally with the in-memory cache; multi-pod with SQLite is not a supported configuration.

## Updates

```bash
docker compose pull
docker compose up -d
```

The `migrator` service runs automatically on startup and applies any new migrations.
