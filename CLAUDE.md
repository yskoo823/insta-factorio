# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What This Is

**insta-factorio** is a Kubernetes-based platform for on-demand Factorio multiplayer game servers. Users hit an HTTP API to spin up ephemeral Factorio pods; game saves are stored in S3 and restored on session creation; UDP traffic is proxied through a gateway service.

## Build & Test Commands

```bash
# Build binaries
go build -o server .
go build -o gateway ./services/gateway
go build -o wrapper ./cmd/factorio-session-wrapper

# Unit tests
go test ./...

# Integration tests (requires a running server via SERVER_URL)
go test -v -tags integ -timeout 120s
SERVER_URL=http://... go test -v -tags integ -run TestCreateSession -timeout 120s

# Deploy (build + push to ECR, then roll out)
./scripts/deploy_server.sh
./scripts/deploy_gateway.sh
kubectl rollout restart deployment/insta-factorio -n insta-factorio
kubectl rollout restart deployment/gateway -n insta-factorio-gateway
```

## Architecture

Three binaries, each in its own container:

### 1. Main Server (`main.go` + `services/handler/`)
HTTP API on `:8080`. Handles `POST /sessions` and `DELETE /sessions/{name}`.

Session creation flow (`services/handler/sessions.go`):
1. Create a Kubernetes pod in namespace `factorio-sessions` with an init container that fetches the save from S3
2. Wait for pod readiness (Factorio binds UDP port 34197 — the readiness probe checks this)
3. Register the pod IP with the gateway to get an external UDP port
4. Annotate the pod with the gateway port (used during cleanup)
5. Record the session in PostgreSQL

Pod startup latency is tracked phase-by-phase via `pod_timings.go`, which watches K8s events and exposes a `create_session_duration_seconds` Prometheus histogram with step labels (`create_pod`, `wait_for_pod_ip`, `pod_scheduled`, `init_container`, `readiness`, `register_with_gateway`, `total`, etc.).

### 2. Gateway (`services/gateway/`)
HTTP registry on `:8081` + UDP proxy. Manages a port range (default 30000–40000).

- `POST /mappings`: allocates a port and starts a bidirectional UDP proxy to a given pod IP
- `DELETE /mappings/{port}`: tears down the proxy and releases the port

One goroutine-based UDP proxy per session. Port allocation and cleanup are the only shared state (protected by a mutex in `registry.go`).

### 3. Factorio Session Wrapper (`cmd/factorio-session-wrapper/`)
Runs inside each Factorio pod. Starts the Factorio process, catches SIGTERM, uploads the save to S3 (60-second timeout), then exits cleanly.

### Database
PostgreSQL via `pgx`. Schema is minimal: a `sessions` table tracking pod names and creation timestamps. Migrations are embedded in the binary via `go:embed` (`db/migrations/`).

### Infrastructure
Terraform in `infra/terraform/` split across three stacks:
- `bootstrap/` — AWS account setup
- `cluster/` — EKS, VPC, networking
- `persistent/` — RDS (PostgreSQL), S3, IAM

Kubernetes client in `k8s/client.go` uses in-cluster config in production and falls back to `~/.kube/config` locally.

## Key Environment Variables

| Variable | Purpose |
|---|---|
| `GATEWAY_URL` | Gateway service URL (defaults to in-cluster DNS) |
| `SAVES_BUCKET` | S3 bucket for game saves |
| `DATABASE_URL` | PostgreSQL connection string |
| `PORT_RANGE_START` / `PORT_RANGE_END` | Gateway UDP port range (default 30000–40000) |
| `AWS_REGION` | AWS region (default `us-west-2`) |
