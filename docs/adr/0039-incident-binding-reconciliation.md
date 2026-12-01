# ADR-0039: Reconcile incident bindings and order notification retries

- Status: accepted
- Decider: claude-senior

A stopped check can leave an incident without a future recovery observation. Resource purge tombstones can disappear during an extended consumer outage. At the delivery edge, a provider can accept a recovery while the original alert waits in a RabbitMQ retry queue.

The incident engine tracks each check's binding version across results, threshold signals and check lifecycle events. A disabled or replaced binding resolves its former open incidents. Legacy observations use binding version one. Volatile scheduling state and configured alert rules have different retention needs. An operator's disabled rule survives a quiet period and a later reactivation of the check. Rules for confirmed permanent deletions expire after 400 days. A self-describing Kafka tombstone carries the same final inactive binding as the terminal record.

Fresh lifecycle events let the engine open incidents using local state. A missing or stale lifecycle fact requires confirmation from the owning services before a new alert. Narrow workload-authorized gRPC methods return effective resource state and the check's current binding. Errors leave the record available for retry. The engine revisits open incidents hourly and stale resource and check inventory entries older than six days. Permanently removed resource IDs cannot be reused. This also repairs incidents created before check lifecycle publication existed.

The notification worker serializes sends per organization, incident and channel. Once a newer incident revision has been durably routed to a channel, an older pending delivery ends as superseded. The durable route exists even if the worker crashes between provider acceptance and recording its receipt. A permanently rejected new revision follows the ordinary dead-letter policy. Waiting for all earlier revisions would delay recovery by the full provider retry window. Superseding a stale alert trades delivery of every historical transition for current on-call state. The incident timeline still records each transition. A crash between remote acceptance and committing the delivery receipt retains the duplicate risk described in ADR-0034.

Rebuilding all incident state from Kafka would require retaining deleted check and resource histories across earlier releases. Owner lookups recover older installations at the cost of bounded internal requests during reconciliation.
