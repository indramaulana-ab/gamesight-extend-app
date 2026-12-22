# Gamesight Extend app template

An open-source [AccelByte Gaming Services (AGS) Extend](https://docs.accelbyte.io/gaming-services/modules/foundations/extend/)
template that connects AGS to [Gamesight](https://gamesight.io). One repo, two Extend apps:

| App | Folder | What it does |
| --- | --- | --- |
| GDPR app | `gdpr-app/` | When a player requests their data or deletes their account, AGS GDPR calls this app, and the app exports or deletes the player's Gamesight data. |
| Event pipe | `event-handler/` | Forwards AGS events (registration, login, purchase) to the Gamesight Measurement API, only with player consent and only for enabled platforms. |

Both apps share `pkg/gamesight` (the Gamesight client) and `pkg/config` (the namespace mapping).

## Configuration shared by both apps

`GAMESIGHT_NAMESPACES` maps each AGS **game namespace** that uses Gamesight to its Gamesight game.
API keys are not written in this value. It names the environment variables (Extend secrets) that
hold them.

```json
{
  "studioa-game1": { "gameId": 1234, "gdprKeyEnv": "GAMESIGHT_GDPR_KEY_GAME1", "ingestKeyEnv": "GAMESIGHT_INGEST_KEY_GAME1" },
  "studioa-game2": { "gameId": 5678, "gdprKeyEnv": "GAMESIGHT_GDPR_KEY_GAME2", "ingestKeyEnv": "GAMESIGHT_INGEST_KEY_GAME2" }
}
```

| Field | Used by | Notes |
| --- | --- | --- |
| `gameId` | both | Gamesight game ID |
| `gdprKeyEnv` | GDPR app | Env var holding a Gamesight API key with the **GDPR** scope |
| `ingestKeyEnv` | event pipe | Env var holding the **In-Game Integration** API key |

Use the **same value in both apps**. A game sent to Gamesight by the event pipe but missing from the
GDPR app would have data that a deletion request never removes.

Namespaces that are not in the mapping are skipped. The player user ID sent to Gamesight is the
player's user ID **in that game namespace**, so the GDPR app deletes exactly what the event pipe sent.

Gamesight Dedicated environments use their own hosts: set `GAMESIGHT_REPORTING_URL` and
`GAMESIGHT_INGEST_URL`.

## Development

```sh
go test ./...
```

Requires Go 1.26 (the `go` command downloads it automatically when `GOTOOLCHAIN=auto`).

## License

MIT, see [LICENSE](LICENSE).
