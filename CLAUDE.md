# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

Build / run locally (requires the env vars below):

```
go build ./...
go run .                          # control-plane API on :8080
go run ./services/gateway         # UDP gateway on :8081 (TCP control)
```

Tests:

```
go test ./...                                          # unit tests
go test -tags integ -run TestAuth ./...                # integ tests, single test
SERVER_URL=http://localhost:8080 \
COGNITO_USER_POOL_ID=$(... terraform output ...) \
  go test -tags integ ./...                            # full integ suite
```

Integration tests live in `integ_test.go` and are guarded by `//go:build integ`. They hit a running server (default `http://localhost:8080`) and call Cognito directly via `AdminConfirmSignUp` / `AdminDeleteUser`, so they need AWS creds and `COGNITO_USER_POOL_ID`. Tests without that env var skip rather than fail.

Build & deploy (each script is a single pipeline — login to ECR, build for `linux/amd64`, push, restart):

```
./scripts/deploy_server.sh        # control plane → deployment/insta-factorio
./scripts/deploy_gateway.sh       # gateway → deployment/gateway
./factorio/build.sh               # session image → restarts daemonset/image-puller
```

All scripts assume AWS profile `terraform` and the EKS cluster `insta-factorio` in `us-west-2`. `image-puller` is a DaemonSet whose only job is to prefetch the factorio image onto every node; restart it after pushing a new session image so nodes pull the new layers (the session pod uses `PullIfNotPresent`, so without this the new image won't be picked up).

## Architecture

Three Go binaries plus a per-session pod:

1. **Control plane** (`main.go`, `services/handler/`) — HTTP API on `:8080`. Owns Postgres, talks to Cognito, S3, Kubernetes, and the gateway. Routes are wired in `main.go`; handlers are split by resource (`auth.go`, `workspaces.go`, `saves.go`, `sessions.go`).
2. **Gateway** (`services/gateway/`) — long-running pod that exposes a TCP control API on `:8081` and listens on a configurable UDP port range (`PORT_RANGE_START`..`PORT_RANGE_END`). On `POST /mappings` it picks a free port, opens a `net.ListenUDP`, and proxies datagrams to a pod IP/port; `DELETE /mappings/{port}` tears it down. Per-client upstream sockets are tracked in `proxy.go` so replies route back to the right player.
3. **Session pod wrapper** (`factorio/wrapper/main.go`) — runs as PID 1 inside the factorio session container. Downloads the save from S3, execs `factorio --start-server`, watches `/proc/net/udp` until port 34197 (`8595` hex) is bound, then PATCHes its own pod status to set the custom readiness gate condition `insta-factorio.io/server-bound`. On SIGTERM it forwards the signal to factorio (which writes a final save), waits up to 60s, then uploads the save back to S3.

### Session lifecycle

`POST /workspaces/{id}/sessions` (`services/handler/sessions.go`) drives the whole thing:

1. Create a pod in namespace `factorio-sessions`, service account `factorio-session`, with the readiness gate `insta-factorio.io/server-bound` and env (`SAVES_BUCKET`, `USER_ID`, `WORKSPACE_ID`, `SAVE_NAME`, `POD_NAME`, `POD_NAMESPACE`).
2. `waitForPodIP` (`pod_timings.go`) watches the pod and returns once it has an IP **and** the readiness-gate condition is True. It also records per-step timings (`pod_scheduled`, `container_start`, `readiness`) into the `create_session_duration_seconds` histogram.
3. Call `POST /mappings` on the gateway with the pod IP and `34197/udp`; the returned external port is what the player connects to.
4. Persist `(pod_name, gateway_port, workspace_id)` in `sessions`.

If any step after pod creation fails, the handler best-effort deletes the pod. `DELETE /workspaces/{id}/sessions/{name}` reverses the dance: release the gateway mapping, delete the pod, delete the row.

The readiness-gate scheme exists because Kubernetes' built-in readiness probes can't easily wait for a UDP listener — the wrapper writes the condition itself once `/proc/net/udp` shows port 34197 bound, and only then does the API consider the session ready to register with the gateway.

### Auth

`handler.RequireAuth` (`middleware.go`) is the single auth middleware. At startup `FetchJWKS` (`jwks.go`) fetches Cognito's JWKS once and builds an in-memory keyfunc — keys are not refreshed, so a Cognito key rotation requires a server restart. The middleware accepts only `token_use=access` access tokens, looks up the local `users.id` by `cognito_sub`, and stuffs it into the request context via `WithUserID`. Handlers retrieve it with `UserIDFromContext` and use it for ownership checks (workspaces are filtered by `user_id`; sessions are reached only via their workspace).

### Storage layout

- **Postgres** (`db/`) — connection opened with `pgx`, migrations under `db/migrations/` are embedded with `//go:embed` and run on every startup via `golang-migrate`. Tables: `users`, `workspaces` (unique on `user_id, name`), `sessions` (FK to `workspaces`, holds `pod_name` and `gateway_port`).
- **S3 saves** — keyed as `{user_id}/{workspace_id}/{name}.zip`. The control plane writes via multipart upload (`saves.go`); the session wrapper downloads at startup and uploads on shutdown using the same key.

### Required env (server)

`SAVES_BUCKET`, `DATABASE_URL`, `COGNITO_CLIENT_ID`, `COGNITO_USER_POOL_ID` are required and the process exits if any is missing. `GATEWAY_URL` defaults to the in-cluster service `http://gateway.insta-factorio-gateway.svc.cluster.local:8081`. AWS region is hard-coded to `us-west-2` in several places (`main.go`, the wrapper, and the JWKS issuer URL).

### Metrics

Prometheus is exposed at `GET /metrics` on the control plane. The session-creation histogram has a `step` label (`create_pod`, `wait_for_ready`, `pod_scheduled`, `container_start`, `readiness`, `register_with_gateway`, `total`); `services/handler/sessions_test.go` asserts each label is observed.

## Infra

`infra/terraform/stacks/` is split into `bootstrap` (one-time IAM/state), `persistent` (Cognito user pool, S3 bucket, RDS), and `cluster` (EKS + Prometheus dashboards). Stacks are intended to be applied in that order. K8s manifests are spread between `k8s/` (the in-Go client) and `infra/k8s/`.
