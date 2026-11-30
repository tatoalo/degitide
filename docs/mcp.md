# Connect a cloud MCP client

Degitide serves Streamable HTTP at `/mcp` on a dedicated HTTPS hostname. It reads saved portfolio data and uses the existing Degitide administrator login to approve each connection. Complete dashboard setup and sync an account before connecting a client.

## Register a client

Choose a client ID and copy the exact HTTPS redirect URI supplied by your cloud client. Generate a random 32-byte client secret with your password manager or `openssl rand -hex 32`. Save the secret in the client. Compute its SHA-256 digest over the secret text, excluding any trailing newline. Run the following in Bash.

```sh
read -rs -p 'Client secret: ' mcp_secret
printf '%s' "$mcp_secret" | openssl dgst -sha256
unset mcp_secret
```

Create `mcp.json` with your public origin, client ID, redirect URI and the resulting 64 hexadecimal characters. Each client gets its own registration. Set `client_name` to the app name users should see during sign-in and consent. If omitted, Degitide shows the registered client ID.

```json
{
  "origin": "https://portfolio-mcp.example.org",
  "clients": {
    "portfolio-assistant": {
      "client_name": "Portfolio Assistant",
      "redirect_uri": "https://assistant.example.org/oauth/callback",
      "secret_sha256": "<64-character SHA-256 digest>"
    }
  }
}
```

Save this Compose override as `compose.mcp.yml` beside `mcp.json` and your deployment manifest. The app's container user needs read access to the file.

```yaml
services:
  app:
    environment:
      DEGITIDE_MCP_CONFIG_FILE: /etc/degitide/mcp.json
    volumes:
      - ./mcp.json:/etc/degitide/mcp.json:ro
```

Start the app with both manifests. Use your existing base manifest and project name for split deployments. For a native installation, set `DEGITIDE_MCP_CONFIG_FILE` to the local file path and configure dashboard authentication. Recreate or restart the app after changing registrations.

```sh
docker compose -f docker-compose.yml -f compose.mcp.yml up -d
```

Point the dedicated hostname at a TLS reverse proxy. Keep the app port bound to loopback or a private network. Set the upstream Host to the configured MCP hostname and overwrite the incoming forwarded protocol. For example, a Caddy instance on the Docker host can use this configuration.

```caddyfile
portfolio-mcp.example.org {
    reverse_proxy 127.0.0.1:8391 {
        header_up Host portfolio-mcp.example.org
        header_up X-Forwarded-Proto https
    }
}
```

Keep `DEGITIDE_ALLOWED_HOSTS` scoped to your private dashboard hosts. Degitide recognizes the MCP hostname from `mcp.json` and serves only OAuth, consent assets, metadata and MCP there. To check discovery, request `/.well-known/oauth-protected-resource/mcp` on the public origin. Its `resource` field should match your full HTTPS MCP URL.

## Connect and revoke

Enter `https://portfolio-mcp.example.org/mcp` in the cloud client, select OAuth, and enter the registered client ID and original secret. The client must support authorization code with S256 PKCE and pre-registered credentials. Degitide advertises the `portfolio:read` scope and accepts client credentials via HTTP Basic or the token request body.

When redirected to Degitide, sign in, select the accounts to share, and approve. Each grant covers those specific account IDs. To add accounts, authorize a new connection. Access tokens last 15 minutes. Refresh exchanges rotate both tokens within a 30-day grant. After that, reconnect to select accounts again.

| Tool | Data |
| --- | --- |
| `list_accounts` | Shared account IDs, names and last successful sync |
| `get_portfolio_snapshot` | Latest saved holdings and broker valuation for one account, including timestamps |
| `list_transactions` | The account’s 100 most recent saved transactions |
| `get_value_history` | Historical securities values by date and currency |

In the private dashboard, open **Accounts → Integrations → MCP clients**. Use **Copy URL** to copy the public endpoint. Under **Account access**, each connection shows its client, shared accounts and expiry. **Revoke access** invalidates that connection’s access and refresh tokens on the next request. Other connections for the same client keep their own grants.

You can also manage grants with the CLI.

```sh
docker compose exec app degitide mcp grants
docker compose exec app degitide mcp revoke --id GRANT_ID
```
