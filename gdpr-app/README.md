# Gamesight GDPR app

An Extend app that AGS GDPR calls when a player requests their data, deletes their account, or has
their account disabled. It exports, removes, or opts out the player's Gamesight data, using the
[AGS GDPR Go SDK](https://github.com/AccelByte/accelbyte-gdpr-go-sdk) and the
[Gamesight GDPR APIs](https://docs.gamesight.io/reference/gdpr-apis).

## What each GDPR call does

GDPR calls the app once for the player's studio account and once for each of the player's game
accounts under the studio. Each call carries that account's namespace and user ID.

| GDPR call | Studio account, or a namespace not in `GAMESIGHT_NAMESPACES` | Mapped game namespace |
| --- | --- | --- |
| `DataDeletion` | success, no Gamesight call | `DELETE /reporting/users/remove`. Gamesight queues the removal; a user it does not know counts as removed. |
| `DataGeneration` | success, nothing exported | `GET /reporting/users/events` and `/reporting/users/touchpoints`, returned as `gamesight-events` and `gamesight-touchpoints` in the player's export |
| `DataRestriction` `restrict=true` | success, no call | `PUT /games/{game_id}/do_not_track` |
| `DataRestriction` `restrict=false` | success, no call | success, no call, and a warning log. Gamesight has no API to undo Do Not Track: remove the player in the Gamesight dashboard. |

A failed Gamesight call returns `success: false`. GDPR retries a deletion on its next run until it
succeeds, and retries a data request with backoff up to its limit. A bad API key (HTTP 403) is
logged at `ERROR`, because GDPR will keep retrying until an operator fixes the key.

Logs and error messages carry the namespace, never the player's user ID. The GDPR SDK itself logs
the user ID at `INFO` when a call starts; that line comes from the SDK, not from this app.

## Environment

| Variable | Required | Default | Notes |
| --- | --- | --- | --- |
| `GAMESIGHT_NAMESPACES` | yes | | See the [root README](../README.md). Each entry needs `gameId` and `gdprKeyEnv`. |
| the key env vars named in `gdprKeyEnv` | yes | | Gamesight API keys with the **GDPR** scope. Store them as Extend secrets. |
| `GDPR_CALL_TIMEOUT` | no | `2m` | Upper bound for one GDPR call, retries included. Keep it under 5 minutes: a data request's upload URL expires after 5. |
| `GAMESIGHT_REPORTING_URL`, `GAMESIGHT_INGEST_URL` | no | Gamesight public hosts | For Gamesight Dedicated environments. |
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
      "name": "gamesight",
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
