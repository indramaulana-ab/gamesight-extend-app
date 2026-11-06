# Gamesight event pipe

An Extend Event Handler that forwards AGS IAM events to the
[Gamesight Measurement API](https://docs.gamesight.io/reference/measurement-api-events)
(`POST /events`).

> **Status: blocked on Gamesight confirming the events and identifiers it needs.**
> Gamesight marks `identifiers.ip` as required, and AGS IAM events carry no IP address. Until that
> is settled, Gamesight may reject every event with HTTP 422. Rejected events are dropped, logged at
> `ERROR`, and counted as `dropped_rejected`. Purchase events are not implemented yet: they need the
> AGS Platform event protos and Gamesight's revenue fields confirmed.

## When an event is sent

Every rule must pass, in this order. Cheap local rules run first, so AGS Legal is only called for
events that would otherwise be sent.

1. The AGS event kind is in `GAMESIGHT_EVENT_MAPPING`.
2. The event's namespace is in `GAMESIGHT_NAMESPACES`. The studio namespace is never mapped.
3. The platform is not in `GAMESIGHT_DISABLED_PLATFORMS`. An event with no platform (registration)
   follows `GAMESIGHT_SEND_WITHOUT_PLATFORM`.
4. The player has accepted the Legal policy `GAMESIGHT_CONSENT_POLICY_ID`. If AGS Legal cannot be
   reached, the event is **not** sent.

The AGS event ID is sent as Gamesight's `transaction_id`, so an event delivered twice is processed
once. The user ID is the player's user ID in the game namespace, the same ID the GDPR app deletes.

| Outcome (`gamesight_events_total{outcome}`) | Redelivered? |
| --- | --- |
| `sent` | no |
| `skipped_unmapped_event`, `skipped_unmapped_namespace`, `skipped_platform_disabled`, `skipped_no_platform`, `skipped_no_consent`, `skipped_consent_unknown` | no |
| `dropped_rejected`: Gamesight answered 4xx (bad key, validation) | no |
| `failed_retryable`: Gamesight answered 429 or 5xx, or did not answer | the handler returns gRPC `UNAVAILABLE` |

## AGS events

| Mapping key | AGS event (IAM) | Platform sent |
| --- | --- | --- |
| `userAccountCreated` | `userAccountCreated` | none |
| `gameUserAccountCreated` | `gameUserAccountCreated` | none |
| `userLoggedIn` | `userLoggedIn` | `userAuthentication.platformId` |
| `userThirdPartyLoggedIn` | `userThirdPartyLoggedIn` | `userAuthentication.platformId` |

Only the mapped kinds are registered as gRPC services, so Extend subscribes the app only to those
topics. The protos and generated code under `proto/` and `pkg/pb/` are copied from AccelByte's
[extend-event-handler-go](https://github.com/AccelByte/extend-event-handler-go) template
(MIT, commit `99e9d0d`).

## Environment

| Variable | Required | Default | Notes |
| --- | --- | --- | --- |
| `GAMESIGHT_NAMESPACES` | yes | | See the [root README](../README.md). Each entry needs `gameId` and `ingestKeyEnv`. |
| the key env vars named in `ingestKeyEnv` | yes | | Gamesight In-Game Integration API keys. Store them as Extend secrets. |
| `GAMESIGHT_EVENT_MAPPING` | yes | | JSON, AGS event kind to Gamesight event type, e.g. `{"gameUserAccountCreated":"registration","userLoggedIn":"login"}` |
| `GAMESIGHT_CONSENT_POLICY_ID` | yes | | AGS Legal policy ID the player must have accepted |
| `AB_BASE_URL`, `AB_CLIENT_ID`, `AB_CLIENT_SECRET` | yes | | Set by Extend. The IAM client needs `ADMIN:NAMESPACE:{namespace}:LEGAL [READ]`. |
| `GAMESIGHT_DISABLED_PLATFORMS` | no | none | Comma-separated platform IDs, e.g. `ps5,xbox` |
| `GAMESIGHT_SEND_WITHOUT_PLATFORM` | no | `true` | Whether events with no platform are sent |
| `GAMESIGHT_CONSENT_CACHE_TTL` | no | `1m` | How long a consent answer is reused. A withdrawn consent stops events at most this long after. |
| `GAMESIGHT_INGEST_URL` | no | Gamesight public host | For Gamesight Dedicated environments |
| `LOG_LEVEL` | no | `info` | `debug` also logs Gamesight error bodies, which can contain user IDs. |
