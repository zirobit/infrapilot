# Notification service

A project administrator can configure up to 16 channels. Use `PUT /notification-channels/{channel_id}` with the channel kind, destination, enabled flag and the incident states to deliver. Reusing the same channel UUID updates its configuration. The service freezes a task's channel list when it first records that incident revision. [Public API](../../contracts/openapi/public.yaml)

| Kind | Destination field | Credentials |
| --- | --- | --- |
| Email | A single mailbox | Configure the operator's implicit-TLS relay with `SMTP_ADDRESS`, `SMTP_FROM` and optional `SMTP_USER`, `SMTP_PASSWORD` and `SMTP_CA_FILE`. |
| Slack | Empty string | Incoming webhook URL on `hooks.slack.com`. |
| Telegram | Chat ID or channel username | Bot token. The bot must be allowed to post in the chat. |
| Webhook | HTTPS URL | Signing secret of at least 32 bytes. |

Mount channel credentials as files named `<organization UUID>.<project UUID>.<channel UUID>.<kind>` in `CHANNEL_SECRET_DIR`. The Helm chart mounts the `notification-channel-credentials` Secret at the default path. Keep webhook URLs with embedded credentials out of configuration. HTTP providers use the SSRF-safe dialer, enforce TLS and reject redirects.

## Verify a signed webhook

Compute HMAC-SHA256 over the exact request body with the channel's secret. Compare the lowercase hex digest to the value following `sha256=` in `X-InfraPilot-Signature` using a constant-time comparison. The signed body includes the delivery ID. Check it matches `X-InfraPilot-Delivery-Id` and persist it with the receiver's side effect before returning success.

## Dead-letter queue

A timeout, HTTP 408, 429 or 5xx triggers retry after 10 seconds, one minute, ten minutes and one hour. Permanent rejections and exhausted tasks enter `notifications.deliver.dlq`. Inspect the incident revision, delivery records and provider configuration. Preserve the original envelope and message ID when replaying an eligible task. Successful channels are skipped. A permanently rejected channel requires operator investigation. A crash after provider acceptance can repeat a send if the provider cannot deduplicate its delivery ID.

The notification dashboard shows retry rate, accepted and failed attempts, delivery latency and dead-letter depth. Delivery records are retained for 30 days. Older envelopes are rejected to prevent a replay after deduplication records expire.

Once a newer revision has been durably routed to the same channel, the worker records an older unsent delivery as `superseded`. It keeps the original attempt count and delivery ID. Other channels for that incident retain their own delivery outcomes.
