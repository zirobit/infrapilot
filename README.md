# InfraPilot

[Русская версия](README.ru.md) · [API reference](contracts/openapi/public.yaml) · [Roadmap](docs/roadmap.md)

InfraPilot is an infrastructure monitoring backend for teams that run several projects. It checks endpoints on a schedule, collects application metrics, and keeps a history of outages. Each project has its own resources and notification channels. Teams manage them through the REST API.

For example, if a checkout API stops responding, the first failed availability check opens an incident and can alert the on-call engineer in Slack. Further failures belong to the same incident. The engineer can acknowledge it, and the next successful check records the recovery and resolves the incident.

## What you can monitor

- **Availability and certificates.** Schedule HTTP, TCP, DNS, ICMP and TLS certificate-expiry checks. Query the results for an individual check.
- **Application metrics.** Send OpenTelemetry metrics over OTLP with a project API key. Query a resource’s time series through the REST API.
- **Incidents.** Read the timeline from the first failure through acknowledgment and recovery. Route notifications by incident state to email, Slack, Telegram or a signed HTTPS webhook.

## Run locally on macOS

You’ll need Homebrew, Go, kubectl and Docker Desktop with at least 8 GB of memory allocated. Run these commands from the repository root. The first build compiles Grafana and Tempo from source and can take a while. [Go toolchain version](go.work)

```sh
make bootstrap
make up PROFILE=obs
make cluster
make kind-platform kind-deps
make deploy-services
```

Docker Compose runs Grafana and the rest of the observability stack. The InfraPilot services run in a local Kubernetes cluster created with kind. Use the health endpoint to check that the API gateway is listening.

```sh
curl -fsS http://localhost:28080/v1/health
# {"status":"ok"}
```

To see a complete incident locally, run `make e2e-m04`. The test starts with a DNS name that fails to resolve, acknowledges one incident, then points the checks at a working domain. It verifies that the local mailbox receives an alert and a recovery email for each incident. It runs without Slack or Telegram credentials.

## Inside a request

This Tempo trace follows a resource being registered. The API gateway receives the HTTP request, calls the control plane over gRPC, and the control plane writes the resource to PostgreSQL.

![Tempo trace of a resource creation request across the API gateway, control plane and PostgreSQL](docs/assets/resource-create-trace.png)

Open Grafana at `http://localhost:3000` with the credentials in the generated `.env` file. The gateway dashboard shows request latency by route. The control-plane dashboard shows RPC latency and PostgreSQL connection pool usage. [Gateway screenshot](docs/assets/gateway-dashboard.png) · [Control-plane screenshot](docs/assets/control-plane-dashboard.png)

## Development status

**M01–M04 are complete.** The current build covers project access, resource inventory, scheduled checks, metrics, incidents and notifications. **M05 is next** and adds host agents. The M04 build passed all 39 CI jobs on both published refs, including a 10,000-check scheduler test and recovery after a runner stops. [Main CI run](https://github.com/zirobit/infrapilot/actions/runs/46726357512) · [M04 tag CI run](https://github.com/zirobit/infrapilot/actions/runs/46726357502)

For service boundaries and message flows, see the [architecture overview](docs/architecture/overview.md). To configure delivery or troubleshoot a service, start with the [operator runbooks](docs/runbooks).
