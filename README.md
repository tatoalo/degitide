# Degitide

Degitide saves your DEGIRO holdings and transactions on your own server. It includes a local dashboard, scheduled syncs, exports, and an optional one-way connection to Sure.

[Try the demo](https://degitide.trade/) · [Download a release](https://github.com/tatoalo/degitide/releases/latest)

## Run with Docker

```sh
git clone https://github.com/tatoalo/degitide.git
cd degitide
docker compose up -d --build
```

Open [the dashboard](http://127.0.0.1:8391), create your local administrator, and connect your DEGIRO account. Your data is stored in the Docker volume. For a remote server, use an SSH tunnel.

To sign in through Authelia, follow the [OpenID Connect guide](docs/oidc.md). You can keep local sign-in available or require OIDC for the dashboard.

## Install the dashboard

Open the dashboard over HTTPS or on the same device at localhost or 127.0.0.1. On a phone, use the HTTPS address of your server. Select **Install app** when available, or use the browser’s install menu. In Safari on iPhone or iPad, choose **Share → Add to Home Screen** and enable **Open as Web App** if offered.

The installed app needs a connection to your server to show your portfolio. It keeps no offline copy of your account data. Scheduled syncs run on the server even when the app is closed.

Connect a cloud assistant to selected accounts through the optional [read-only MCP endpoint](docs/mcp.md).

See the [operating guide](docs/usage.md) for the CLI, backups and remote access, or the [split deployment guide](docs/split-deployment.md) for service isolation.

## Test sync recovery

`go test ./internal/scheduler` includes a fixed sequence of complete and interrupted imports. To run [Tear](https://github.com/anomalyco/tear) against the scheduler with generated sequences, run `npm ci --prefix tests/tear` and `npm test --prefix tests/tear`. Each sequence uses an isolated SQLite database and a synthetic worker. Set `PBT_REPLAY` to a failure token to repeat a case.

[MIT license](LICENSE). Degitide is independent of DEGIRO.
