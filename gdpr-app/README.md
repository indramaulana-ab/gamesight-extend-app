# Gamesight GDPR app

An Extend app that AGS GDPR calls when a player requests their data or deletes their account. It
exports or removes the player's Gamesight data, using the
[AGS GDPR Go SDK](https://github.com/AccelByte/accelbyte-gdpr-go-sdk) and the
[Gamesight GDPR APIs](https://docs.gamesight.io/reference/gdpr-apis).

## What each GDPR call does

GDPR calls the app once for the player's studio account and once for each of the player's game
accounts under the studio. Each call carries that account's namespace and user ID.

| GDPR call | Studio account, or a namespace not in `GAMESIGHT_NAMESPACES` | Mapped game namespace |
| --- | --- | --- |
| `DataDeletion` | success, no Gamesight call | `DELETE /reporting/users/remove`. Gamesight queues the removal; a user it does not know counts as removed. |
| `DataGeneration` | success, nothing exported | `GET /reporting/users/events` and `/reporting/users/touchpoints`, returned as `gamesight-events` and `gamesight-touchpoints` in the player's export. A module with no records is left out, and a user Gamesight does not know has no records; if neither module has records, nothing is uploaded. |
| `DataRestriction` | success, no call | success, no call (see below) |
| `PlatformAccountClosure` | skipped | `DELETE /reporting/users/remove` for each linked game account (see below) |

`DataRestriction` is not forwarded to Gamesight. AGS data restriction hides a player from other
players; players never see Gamesight, which is an attribution tool for the studio. Gamesight's Do
Not Track list also has no API to take a player off it, so a restriction lifted in AGS could never
be honoured. A player who wants their Gamesight data gone requests account deletion.

`PlatformAccountClosure` is called when a player closes the Steam, Xbox or PlayStation account
their AGS account is linked to, if the app is registered in GDPR's platform account closure
configuration (`/gdpr/admin/namespaces/{namespace}/services/platforms/closure/config`), which is
separate from the services configuration below. GDPR passes every linked AGS account; the app
removes the player's Gamesight data for each mapped game account. Note: AGS GDPR currently looks
up a closure `EXTEND` app in the publisher namespace only, so this registration does not reach an
app deployed in a game namespace yet.

A failed Gamesight call returns `success: false`. GDPR retries a deletion on its next run until it
succeeds, and retries a data request with backoff up to its limit. A bad API key (HTTP 403) is
logged at `ERROR`, because GDPR will keep retrying until an operator fixes the key.

Logs and error messages carry the namespace, never the player's user ID or platform user ID. The
GDPR SDK logs every call with the user ID at `INFO`, so the app keeps the SDK's logs at `WARN` and
above.

The app does not check a token on its gRPC calls. For an `EXTEND` registration AGS GDPR sends a
delegate token, but the app relies on the Extend platform's network isolation instead, so never
expose its gRPC port outside the cluster.

## Deploy on Extend

Create the app as an **Override** app (`ags extend create-app … --json '{"scenario":"function-override"}'`)
in a game namespace. AGS GDPR finds an `EXTEND` registration through the Extend app manager and
calls the app's internal gRPC address on port 6565, which is what an Override app serves. Build from
the repo root:

```sh
ags extend image-upload --namespace <ns> --app <app> --image-tag <tag> --work-dir . --dockerfile gdpr-app/Dockerfile --login
```

## Environment

| Variable | Required | Default | Notes |
| --- | --- | --- | --- |
| `GAMESIGHT_NAMESPACES` | yes | | See the [root README](../README.md). Each entry needs `gameId` and `gdprKeyEnv`. |
| the key env vars named in `gdprKeyEnv` | yes | | Gamesight API keys with the **GDPR** scope. Store them as Extend secrets. |
| `GDPR_CALL_TIMEOUT` | no | `2m` | Upper bound for one GDPR call, retries included. AGS GDPR sets no deadline of its own, so this is the only one. Keep it under 5 minutes: a data request's upload URL expires after 5. |
| `GAMESIGHT_REPORTING_URL`, `GAMESIGHT_INGEST_URL` | no | Gamesight public hosts | For Gamesight Dedicated environments, or a local stub. |
| `GRPC_PORT`, `METRICS_PORT` | no | `6565`, `8080` | Only for a local run next to other services. Extend uses the defaults. |
| `LOG_LEVEL` | no | `info` | `debug` also logs Gamesight error bodies, which can contain user IDs. |

## Register the app with AGS GDPR

There is no Admin Portal page for this yet. Register the app through the GDPR API, on the
**publisher namespace** (Private Cloud) or the **studio namespace** (Shared Cloud):

```http
PUT /gdpr/admin/namespaces/{studioNamespace}/services/configurations
Authorization: Bearer <token with ADMIN:NAMESPACE:{studioNamespace}:GDPR:CONFIGURATION [UPDATE]>

{
  "services": [
    {
      "id": "gamesight",
      "type": "EXTEND",
      "extendConfig": { "namespace": "studioa-game1", "appName": "gamesight-gdpr-app" }
    }
  ]
}
```

The PUT replaces the whole list, so include any services already registered (read them first with
`GET` on the same path). `extendConfig.namespace` is the game namespace the app is deployed in.

## Test locally

```sh
GAMESIGHT_NAMESPACES='{"studioa-game1":{"gameId":1234,"gdprKeyEnv":"GS_GDPR_KEY"}}' \
GS_GDPR_KEY=<key> go run ./gdpr-app

grpcurl -plaintext -d '{"namespace":"studioa-game1","userId":"<user id>"}' localhost:6565 accelbyte.gdpr.registered.v1.GDPR/DataDeletion
```

Without a Gamesight account, set `GAMESIGHT_REPORTING_URL` to a local server that answers the three
`/reporting/users/*` endpoints.
