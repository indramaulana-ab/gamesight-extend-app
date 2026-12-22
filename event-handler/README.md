# Gamesight event pipe

An Extend Event Handler that forwards AGS IAM login events and AGS purchases to the
[Gamesight Measurement API](https://docs.gamesight.io/reference/measurement-api-events)
(`POST /events`), and derives each player's registration from their first consented login.

> **Status: waiting on Gamesight to confirm the identifiers it needs.** AGS events reach Extend
> without the player's IP address (see [Identifiers](#identifiers)). Gamesight accepts an event with
> no `ip` field and records the request's source address instead, which is the cluster's egress IP.

## When an event is sent

The app subscribes to two IAM events, `userLoggedIn` and `userThirdPartyLoggedIn`. Every rule must
pass, in this order. Cheap local rules run first, so AGS Legal is only called for events that would
otherwise be sent.

1. It is a real login. IAM also publishes `userLoggedIn` on every token refresh, with
   `userAuthentication.refresh = true`; those are skipped.
2. The event's namespace is in `GAMESIGHT_NAMESPACES`. The studio namespace is never mapped.
3. The platform is not in `GAMESIGHT_DISABLED_PLATFORMS`. A login with no platform (a username,
   email or phone password login) follows `GAMESIGHT_SEND_WITHOUT_PLATFORM`.
4. The player has accepted the Legal policy `GAMESIGHT_CONSENT_POLICY_ID`. If AGS Legal cannot be
   reached, nothing is sent.

A login that passes sends two Gamesight events, registration first:

| Gamesight event | `transaction_id` | Effect |
| --- | --- | --- |
| registration (`GAMESIGHT_REGISTRATION_EVENT_TYPE`) | `registration:<userId>` | Gamesight processes one event per `transaction_id`, so only the player's first consented login registers them. |
| login (`GAMESIGHT_LOGIN_EVENT_TYPE`) | the AGS event ID | A redelivered AGS event is counted once. |

Registration is taken from logins because IAM's account-created events can't be used for it:

- A headless account created by a platform login never publishes `userAccountCreated`.
- `thirdPartyAccountCreated` is also published when a platform is linked to an existing account.
- `gameUserAccountCreated` is also published on link flows and user-mapping lookups.
- All three carry the publisher user ID in their envelope, not the game user ID.

The user ID sent is the envelope `userId` of the login event: the player's user ID in the game
namespace, the same ID the GDPR app deletes.

Known limitations:

- The registration timestamp is the player's first consented login, not the moment the account was
  created.
- IAM also publishes `userLoggedIn` for a token exchange to another namespace and for a one-time link
  code. No field tells them apart from a real login yet, so they are forwarded as logins.

## Purchases

The app also subscribes to two AGS Platform events and sends each purchase as one Gamesight event
(`GAMESIGHT_PURCHASE_EVENT_TYPE`):

| AGS event | gRPC service | What it is | `transaction_id` |
| --- | --- | --- | --- |
| `orderFulfilled` | `OrderProcessingOrderFulfilledService` | An AGS store order, paid and granted | `order:<orderNo>` |
| `iapProcessed` | `IapProcessingIapProcessedService` | A purchase on Steam, Xbox, PlayStation, Apple, Google, Epic Games or Twitch, synced to AGS | `iap:<iapOrderNo>` |

A purchase is sent only when every rule passes, in this order:

1. It was fulfilled. `iapProcessed` is also published for a purchase that was only verified, or
   that failed.
2. It is not a sandbox (test) purchase, unless `GAMESIGHT_PURCHASE_INCLUDE_SANDBOX=true`.
3. It was not paid in virtual currency, unless `GAMESIGHT_PURCHASE_INCLUDE_VIRTUAL=true`. Those are
   then sent without revenue.
4. The namespace is in `GAMESIGHT_NAMESPACES`.
5. The IAP store is not in `GAMESIGHT_DISABLED_PLATFORMS`. Its names are `steam`, `xbox`,
   `playstation`, `apple`, `google`, `epicgames` and `twitch`; an AGS store order has none.
   `GAMESIGHT_SEND_WITHOUT_PLATFORM` applies to logins only.
6. The buyer has accepted the Legal policy `GAMESIGHT_CONSENT_POLICY_ID`.

Revenue (`revenue_amount` in major units, `revenue_currency`):

| Source | Amount |
| --- | --- |
| AGS store order, real money | `actualPaid` (after discounts) divided by 10^`currency.decimals`, so 499 with 2 decimals is 4.99 |
| AGS store order, virtual currency | none |
| Apple | `price` / 1000: AGS copies Apple's price, which is in milliunits |
| Steam, Xbox, PlayStation | `price` as the game sent it when syncing, taken as major units |
| Google, Epic Games, Twitch | none: AGS leaves the price empty |

A purchase with no amount or no currency is still sent, without revenue. `identifiers.country` and
`identifiers.language` come from the order's `region` and `language`.

Refunds and chargebacks are not forwarded.

## Outcomes

| Outcome (`gamesight_events_total{kind,event,outcome}`) | Redelivered? |
| --- | --- |
| `sent` | no |
| `skipped_refresh`, `skipped_unmapped_namespace`, `skipped_platform_disabled`, `skipped_no_platform`, `skipped_no_consent`, `skipped_consent_unknown`, and for purchases `skipped_not_fulfilled`, `skipped_sandbox`, `skipped_virtual_currency` (with `event="none"`) | no |
| `registration_rejected`: Gamesight answered a registration with a 4xx other than 401/403, most likely because the player is already registered. Logged at `DEBUG`. | no |
| `dropped_rejected`: Gamesight answered a login or purchase with a 4xx, or a registration with 401/403 (bad key) | no |
| `failed_retryable`: Gamesight answered 429 or 5xx, or did not answer | the handler returns gRPC `UNAVAILABLE`, and the whole event is redelivered |

On a redelivery both events are sent again with the same transaction IDs, so whatever Gamesight
already accepted is not counted twice.

## Identifiers

| Gamesight field | Source |
| --- | --- |
| `user_id` | envelope `userId` (game-namespace user ID) |
| `identifiers.platform` | `userAuthentication.platformId`, lower-cased; empty for a password login |
| `identifiers.country` | `loginLocation.country` (resolved by IAM from the login IP), else `userAccount.country` |
| `identifiers.ip` | not sent |

IAM puts the login IP in the event on Kafka, but Extend's Kafka-to-gRPC bridge parses each event
into its own copy of the IAM proto and drops any field that proto does not have. The proto has no
`ip` field, so the app never receives it.

## AGS login events

| AGS event (IAM) | gRPC service | Platform |
| --- | --- | --- |
| `userLoggedIn` | `UserAuthenticationUserLoggedInService` | Filled for a web login through a platform, the v1 platform grant and authenticate-with-link; empty for a password login |
| `userThirdPartyLoggedIn` | `UserAuthenticationUserThirdPartyLoggedInService` | Always filled |

The protos and generated code under `proto/` and `pkg/pb/` are copied from AccelByte's
[extend-event-handler-go](https://github.com/AccelByte/extend-event-handler-go) template
(MIT, commit `99e9d0d`). `LoginLocation` and the `loginLocation` field on the two login payloads
were added from the current IAM schema, with the same field numbers as the Extend bridge.
The purchase protos `proto/ecommerce/order/v1/order.proto` and
`proto/ecommerce/integration/v1/integration.proto` are copied unchanged from the Extend bridge
(`kafka-connect-grpc-bridge`, commit `4d9c994`), so their field numbers match what Extend sends.
Regenerate with (for a purchase proto, use `ecommerce/order` or `ecommerce/integration` and package
name `order` or `integration`):

```sh
cd event-handler
tmp=$(mktemp -d) && out=$(mktemp -d)
ln -s "$PWD/proto" "$tmp/accelbyte-asyncapi"   # keeps the template's source path
src=accelbyte-asyncapi/iam/account/v1/account.proto
pkg="M$src=github.com/AccelByte/gamesight-extend-app/event-handler/pkg/pb/iam/account/v1;account"
protoc --proto_path="$tmp" \
  --go_out="$out" --go_opt=paths=source_relative --go_opt="$pkg" \
  --go-grpc_out="$out" --go-grpc_opt=paths=source_relative --go-grpc_opt="$pkg" \
  --go-grpc_opt=require_unimplemented_servers=false \
  "$src"
cp "$out"/accelbyte-asyncapi/iam/account/v1/*.go pkg/pb/iam/account/v1/
```

The checked-in code was generated with protoc 3.21.9, protoc-gen-go 1.36.11 and
protoc-gen-go-grpc 1.6.0. New messages go at the end of the proto's message list, so the generated
code of the existing ones keeps its indexes.

## Deploy on Extend

Create the app as an **Event Handler** (`ags extend create-app … --json '{"scenario":"event-handler"}'`)
in the game namespace whose events it forwards. Extend subscribes it to the topics of the gRPC
services the app registers (two IAM topics, and the two Platform topics unless purchases are turned
off); nothing is chosen in the Admin Portal. Build from the repo root:

```sh
ags extend image-upload --namespace <ns> --app <app> --image-tag <tag> --work-dir . --dockerfile event-handler/Dockerfile --login
```

## Environment

| Variable | Required | Default | Notes |
| --- | --- | --- | --- |
| `GAMESIGHT_NAMESPACES` | yes | | See the [root README](../README.md). Each entry needs `gameId` and `ingestKeyEnv`. |
| the key env vars named in `ingestKeyEnv` | yes | | Gamesight In-Game Integration API keys. Store them as Extend secrets. |
| `GAMESIGHT_CONSENT_POLICY_ID` | yes | | AGS Legal policy the player must have accepted. Use the **base policy ID**: accepting any country policy under it counts, including country policies added later (picked up within `GAMESIGHT_CONSENT_CACHE_TTL`). A country policy ID also works, but then only players shown that country's policy can consent. |
| `AB_BASE_URL` | yes | | Set by Extend. |
| `AB_CLIENT_ID`, `AB_CLIENT_SECRET` | yes | | An IAM client you create and set on the app (the secret as an Extend secret). It needs `ADMIN:NAMESPACE:{namespace}:LEGAL [READ]`. |
| `GAMESIGHT_LOGIN_EVENT_TYPE` | no | `login` | Gamesight event type sent for a login |
| `GAMESIGHT_REGISTRATION_EVENT_TYPE` | no | `registration` | Gamesight event type sent with each login. Set it to `none` to turn registration off (the Extend CLI refuses an empty value). |
| `GAMESIGHT_PURCHASE_EVENT_TYPE` | no | `purchase` | Gamesight event type sent for a purchase. Set it to `none` to turn purchases off; the purchase topics are then not subscribed. |
| `GAMESIGHT_PURCHASE_INCLUDE_VIRTUAL` | no | `false` | Also send store orders paid in virtual currency, without revenue |
| `GAMESIGHT_PURCHASE_INCLUDE_SANDBOX` | no | `false` | Also send sandbox (test) purchases |
| `GAMESIGHT_DISABLED_PLATFORMS` | no | none | Comma-separated platform IDs, e.g. `ps5,xbox`. For purchases, the IAP store names listed under [Purchases](#purchases). |
| `GAMESIGHT_SEND_WITHOUT_PLATFORM` | no | `true` | Whether logins with no platform are sent |
| `GAMESIGHT_CONSENT_CACHE_TTL` | no | `1m` | How long a consent answer is reused. A withdrawn consent stops events at most this long after. |
| `GAMESIGHT_INGEST_URL` | no | Gamesight public host | For Gamesight Dedicated environments |
| `LOG_LEVEL` | no | `info` | `debug` also logs Gamesight error bodies, which can contain user IDs. |

`GAMESIGHT_EVENT_MAPPING` from earlier versions is no longer read; the app refuses to start while it
is set, so a stale mapping is not silently ignored.
