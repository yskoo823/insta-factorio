# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

A serverless-style Factorio multiplayer server platform on AWS EKS. Clients hit an HTTP API to spin up a dedicated Factorio pod for a save, the pod's UDP port gets multiplexed through a public gateway, and the save is round-tripped to S3 on session start/stop.

## Build, deploy, and test

The Go module is `github.com/yunseong/insta-factorio` (Go 1.25). The AWS account/region/ECR registry are hard-coded in deploy scripts: account `ACCOUNT_ID`, region `us-west-2`, AWS CLI profile `terraform`.

- `./scripts/deploy_server.sh` — build+push the API server image and `kubectl rollout restart deployment/insta-factorio -n insta-factorio`. Builds the root `Dockerfile`.
- `./scripts/deploy_gateway.sh` — build+push the gateway image and restart `deployment/gateway -n insta-factorio-gateway`. Builds the root `Dockerfile` against the gateway target — note this script uses the wrong Dockerfile (`-f Dockerfile`); the gateway has its own at `services/gateway/Dockerfile`. If touching this, verify the script.
- `./factorio/build.sh` — build+push the Factorio session image (`factorio/Dockerfile`). Does **not** restart anything; pods pick it up on the next `CreateSession`. The DaemonSet `image-puller` (declared in `infra/terraform/stacks/cluster/main.tf`) pre-pulls `:latest` to every node so cold-start latency stays low.
- `go test ./...` — unit tests (uses `k8s.io/client-go/kubernetes/fake` and `go-sqlmock`).
- `go test -v -tags integ -run TestCreateSession -timeout 120s` — integration test against a live deployment. Requires `SERVER_URL` env var (see `temp.txt` for the load balancer hostname). The `//go:build integ` tag excludes it from `go test ./...`.

Terraform lives in `infra/terraform/stacks/{bootstrap,persistent,cluster}`. They are separate states linked via `terraform_remote_state` (cluster reads persistent's outputs). Persistent owns ECR, the saves S3 bucket, the gateway EIP, and IAM. Cluster owns the VPC, EKS, RDS, all Helm releases, and most kubernetes_* resources.

## Architecture

There are **three** independent binaries plus the Factorio engine:

1. **API server** (`main.go` → `services/handler`). HTTP server on `:8080` with `POST /sessions` and `DELETE /sessions/{name}`. Runs in-cluster as `deployment/insta-factorio`. Required env: `SAVES_BUCKET`, `DATABASE_URL`, `GATEWAY_URL`.
2. **Gateway** (`services/gateway`). HTTP control plane on `:8081` (`POST /mappings`, `DELETE /mappings/{port}`) plus a UDP proxy that listens on a configurable port range (default 30000–40000) and forwards each allocated public port to a specific pod IP+port. Runs as a `host_network: true` deployment on a dedicated single-node `gateway` node group with an Elastic IP attached by the `eip-associate` DaemonSet. The gateway and its node group's security group both open the UDP range.
3. **Factorio session wrapper** (`factorio/wrapper/main.go`). The pod's PID 1. Downloads `<SAVE_NAME>.zip` from `s3://$SAVES_BUCKET`, execs `/opt/factorio/bin/x64/factorio --start-server …`, and on SIGTERM forwards the signal so Factorio autosaves cleanly, then uploads the save back to S3. Pod `terminationGracePeriodSeconds=120` exists to give this upload time to finish.

### Session creation flow (`services/handler/sessions.go`)

`CreateSession` is the only non-trivial state machine. Steps, each instrumented as a histogram label on `create_session_duration_seconds`:

1. Build a Pod spec with name `factorio-session-<req.Name>` in namespace `factorio-sessions` and create it via the k8s API.
2. **Watch** the pod (no polling — see commit `3a3e645`) until it has a PodIP and `ContainersReady=True`. The readiness probe is `grep -qi 8595 /proc/net/udp` — i.e., wait until Factorio has actually bound its UDP port (8595 hex = 34197 dec). `pod_timings.go` decomposes the wait into `pod_scheduled` / `container_start` / `readiness` sub-metrics from pod conditions.
3. `POST /mappings` to the gateway with `{pod_ip, pod_port}`; gateway picks a free port from its range and starts a `portProxy` for it.
4. Annotate the pod with `insta-factorio/gateway-port=<port>` so `DeleteSession` can later find which port to release.
5. `INSERT INTO sessions (pod_name)` (UUID + timestamp default).

If any step after the pod is created fails, the handler best-effort deletes the pod before returning. Database insertion is the last step and does **not** trigger pod cleanup on failure.

### Gateway internals (`services/gateway/{registry,proxy}.go`)

The registry is an in-memory map under a single mutex; allocation linearly scans the port range for the first free slot. Each `portProxy` opens one `net.ListenUDP` and tracks per-client `*net.UDPConn` upstream sockets keyed by client address — so each remote player gets a dedicated socket to the pod, which is what Factorio's UDP protocol needs to demultiplex players. Releasing a port closes the listener and all upstream sockets. **All gateway state is in-memory; restarting the gateway loses every active mapping.** The deployment uses `strategy: Recreate` for that reason.

### Database (`db/db.go` + `db/migrations`)

PostgreSQL on RDS, accessed via `pgx/stdlib`. Migrations are embedded with `//go:embed` and applied with `golang-migrate` on every server startup. `kubernetes_pod.rds_proxy` (a `socat` pod in the `insta-factorio` namespace) exists as a port-forward target for `psql` from a developer's laptop — see `temp.txt` for the workflow.

## Conventions worth knowing

- Prometheus metrics live in `services/metrics/metrics.go`; new histograms should follow the existing `step` label convention so the Grafana dashboard (`infra/terraform/stacks/cluster/dashboards/CreateSession-dashboard.json`) keeps working. The `null_resource.service_monitor` in cluster TF applies `service-monitor.yaml` via `kubectl` after `helm_release.prometheus`.
- Logging uses `slog` JSON to stdout; the `CreateSession` log line is the canonical place to add new per-step timings (it's parsed by `sessions_test.go`, which asserts specific field names).
- The pod-readiness probe and the test in `sessions_test.go` reference an init container `fetch-save`. As of commit `495cfbf` the save download moved into the wrapper and the init container is gone — the test currently asserts a stale shape and will fail until updated.
- `temp.txt` is gitignored and holds the developer's scratch buffer of one-off `curl`, `kubectl`, `aws s3 cp`, and `psql` commands. Useful as a reference for the live LB hostname and the integration-test invocation; don't treat it as documentation.
