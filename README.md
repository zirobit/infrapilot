# InfraPilot

**English** · [Русский](README.ru.md) · [![CI on main](https://github.com/zirobit/infrapilot/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/zirobit/infrapilot/actions/workflows/ci.yml)

InfraPilot monitors infrastructure across organizations and projects. Register a resource, schedule a check against it, and read its results through the REST API. Applications can also send OpenTelemetry metrics for the same resource. When a check fails, InfraPilot opens an incident, routes notifications to the project’s responders, and records the recovery on the same timeline. Each organization controls who can see its data.

## Project progress

| Milestone | What it delivers | Status |
| --- | --- | --- |
| M01 · Engineering platform | Local Kubernetes deployment, CI, metrics, logs and traces | Complete |
| M02 · Identity and inventory | Organizations, projects, roles, API keys and resource management | Complete |
| M03 · Checks and telemetry | Scheduled probes, OTLP metrics ingestion, time-series storage and queries | Complete |
| M04 · Incidents and notifications | Incident timelines, acknowledgment, recovery and per-project notification routes | Complete |
| M05 · Agents | Agent enrollment, host metrics and certificate rotation | Next |

> **M04 acceptance on Kubernetes**
>
> Twenty scheduled checks failed and recovered. InfraPilot opened twenty incidents and the local TLS mail relay received exactly one alert and one recovery for each. Signed webhook delivery was also verified end to end. Slack and Telegram each displayed one incident alert and one recovery in a dedicated live test. [Acceptance criteria](docs/roadmap.md)

> **M03 in numbers**
>
> With 10,000 checks configured across three runners on a kind cluster, all 15,584 observed check starts were within five seconds of schedule. In a separate recovery test, the surviving runners reclaimed 136 leases after a runner pod was killed. The system recorded exactly 300 results for 300 checks. [View the CI run](https://github.com/zirobit/infrapilot/actions/runs/46412877639)

The [full roadmap](docs/roadmap.md) covers all ten milestones and their acceptance criteria.

## What happens to a check?

1. **Configure it.** Through the API gateway, choose a project and a resource, then create an HTTP, TCP, DNS, ICMP or TLS certificate-expiry check. The gateway accepts Keycloak tokens and API keys.
2. **Run it.** A check runner claims scheduled work using a time-limited lease. If the runner stops, another replica can take over. The runner publishes its result to Kafka through a transactional outbox.
3. **Read the result.** The stream processor writes results and metrics to TimescaleDB. Use the REST API to retrieve a check’s history or a resource’s metrics. Applications can send metrics directly to the OTLP receiver using a project API key. [Public API contract](contracts/openapi/public.yaml) · [OTLP setup](docs/runbooks/telemetry-ingestion.md)

4. **Respond.** List open incidents for the project, inspect the timeline and acknowledge a specific revision. Repeated failures share the same incident. Recovery resolves it, and a later outage reopens it. [Incident runbook](docs/runbooks/incident-engine.md) · [Notification setup](docs/runbooks/notification-service.md)

## Inside a running deployment

This Tempo trace follows a single resource creation request on a local kind cluster. The gateway accepts the HTTP request, calls the control plane over gRPC, and the control plane writes to PostgreSQL. Each bar shows how much time one operation took.

![Tempo trace showing the gateway request, control-plane RPCs and PostgreSQL spans](docs/assets/resource-create-trace.png)

<details>
<summary>Gateway and control-plane dashboards in Grafana</summary>

**API gateway.** Compare incoming request volume with route latency and upstream RPC time.

![Grafana dashboard showing gateway traffic, latency, rate limiting and upstream calls](docs/assets/gateway-dashboard.png)

**Control plane.** Inspect RPC latency alongside database connections and pool wait time.

![Grafana dashboard showing control-plane RPCs and PostgreSQL connection pool metrics](docs/assets/control-plane-dashboard.png)

</details>

## Run it locally on macOS

Install Homebrew, Go (see [go.work](go.work)), kubectl and Docker Desktop. Allocate at least 8 GB of memory to Docker Desktop. From the repository root, run the following commands in order.

```sh
make bootstrap
make up PROFILE=obs
make cluster
make kind-platform kind-deps
make deploy-services
make e2e-m03
make e2e-m04
```

The first run builds patched dependency images locally, including Grafana and Tempo. Allow extra time and disk space for Go compilation. Docker reuses these layers on subsequent runs.

The first acceptance test reads a scheduled check’s result through the API. The second follows failures through acknowledgment, recovery and delivery to a local test mailbox. Open Grafana at `http://localhost:3000` using the credentials in the generated local `.env` file. Run `make verify` for lint, race-enabled unit tests and Docker-backed integration tests.

[Architecture](docs/architecture/overview.md) · [Data and messaging](docs/architecture/data.md) · [Security](docs/architecture/security.md) · [Failure scenarios](docs/architecture/failure-scenarios.md) · [Design decisions](docs/adr/README.md) · [Operator runbooks](docs/runbooks)
