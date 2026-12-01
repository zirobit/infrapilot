# ADR-0038. Delegated principals and database identity

- Status: accepted
- Decider: claude-senior

## Context

The gateway verifies identity-provider claims. Check, query, incident and notification services also call the control plane to authorize actions for a user. An authorization lookup must preserve the identity directory used for organization membership and verified-email invitations.

## Decision

The gateway alone can provision a user or refresh profile claims. An allow-listed service may forward an existing subject to its permitted RPCs. The control plane looks up that subject inside a read-only transaction and rejects unknown subjects. API keys retain their per-operation scope, expiry and revocation checks. Shared gateway profile lookups have a five-second deadline that includes connection acquisition. Each caller can leave as soon as its own deadline expires.

Giving every delegated service authority to synchronize profiles would expand the trust boundary to all those workloads. Issuing separately signed identity assertions for each hop would require key distribution and rotation. A read-only lookup uses the existing gateway and mTLS identities at the cost of one indexed database read per delegated user request.

Existing email claims carry no author provenance. An additive migration records the exact address attested by a gateway login on the updated service. Invitations require that attestation to match the current verified address. Existing organization memberships remain keyed by the user's immutable ID.

In staging and production, PostgreSQL clients verify the server certificate chain and hostname for every configured destination, including fallback hosts. The service validates credentials against the connected database before using an application, maintenance or migration pool. ADR-0018 defines the role names and grants. Checking the connection string alone cannot establish the privileges assigned by PostgreSQL.

## Verification

The gRPC integration suite covers profile preservation and unknown subjects with a real delegated certificate. The control-plane service suite covers caller cancellation during pool exhaustion. The PostgreSQL suite covers strict TLS configuration, multiple hosts and role mismatches.
