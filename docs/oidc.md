# Dashboard sign-in with Authelia

Degitide has one workspace. The configured OpenID Connect (OIDC) identity gets administrator access to **all accounts**. Access requires an exact match on issuer and subject (`sub`). DEGIRO credentials, SimpleFIN feeds and MCP authorization are separate.

## Register the client

Start with a working Authelia OIDC provider and a dashboard served at an HTTPS origin such as `https://portfolio.example.com`. Have your reverse proxy preserve the public Host, overwrite `X-Forwarded-Proto` with `https` and restrict direct access to the backend. Exclude callback query strings from access logs.

Generate a [client secret and digest](https://www.authelia.com/integration/openid-connect/frequently-asked-questions/) with the Authelia CLI.

```sh
authelia crypto hash generate pbkdf2 --variant sha512 --random --random.length 72 --random.charset rfc3986
```

Save the password for Degitide. Put the digest in [Authelia's client list](https://www.authelia.com/configuration/identity-providers/openid-connect/clients/) and replace the example hostname. The redirect URI must match exactly.

```yaml
identity_providers:
  oidc:
    clients:
      - client_id: degitide
        client_name: Degitide
        client_secret: '<digest>'
        public: false
        authorization_policy: two_factor
        redirect_uris:
          - https://portfolio.example.com/auth/oidc/callback
        scopes: [openid]
        grant_types: [authorization_code]
        response_types: [code]
        response_modes: [query]
        token_endpoint_auth_method: client_secret_basic
        require_pkce: true
        pkce_challenge_method: S256
```

Find the administrator's OpenID UUID in an [Authelia identifier export](https://www.authelia.com/reference/cli/authelia/authelia_storage_user_identifiers_export/). Run the CLI with your Authelia configuration and storage access. Keep the export private and remove it after use.

```sh
authelia storage user identifiers export --file identifiers.yml
```

The example client uses the public identifier with an empty sector. If the user has no OpenID identifier yet, [create one](https://www.authelia.com/reference/cli/authelia/authelia_storage_user_identifiers_add/) with `authelia storage user identifiers add YOUR_USERNAME --service openid`, then export again. For a pairwise client use the UUID for its sector.

## Configure Degitide

For the default Docker Compose deployment, first complete local setup privately. Add the following to a private `.env` file and replace the placeholders. Preserve any other allowed hosts you need.

```dotenv
DEGITIDE_ALLOWED_HOSTS=127.0.0.1,localhost,[::1],portfolio.example.com
DEGITIDE_OIDC_ORIGIN=https://portfolio.example.com
DEGITIDE_OIDC_ISSUER=https://auth.example.com
DEGITIDE_OIDC_CLIENT_ID=degitide
DEGITIDE_OIDC_CLIENT_SECRET=<password>
DEGITIDE_OIDC_SUBJECT=<administrator-uuid>
DEGITIDE_OIDC_ONLY=false
```

Use the issuer exactly as advertised in discovery. The dashboard origin has no path or trailing slash. You can instead set `DEGITIDE_OIDC_CLIENT_SECRET_FILE` to a mounted, readable file inside the app container and omit `DEGITIDE_OIDC_CLIENT_SECRET`. Native deployments also need `DEGITIDE_API_TOKEN` or `DEGITIDE_API_TOKEN_FILE`. Compose supplies this automatically.

Run `docker compose up -d --build app` and select **Sign in with OpenID Connect** at the HTTPS dashboard. Test in a private window. The app contacts the provider on first sign-in. In the split deployment the app's networks are internal. Provide a private route to the issuer's discovery, token and signing-key endpoints with valid HTTPS before enabling OIDC. The browser also needs access to Authelia.

## Require OIDC

With `DEGITIDE_OIDC_ONLY=false`, the local password, existing local sessions and dashboard HTTP Basic token still work independently of Authelia. To enforce Authelia sign-in, set `DEGITIDE_OIDC_ONLY=true` and recreate the app. This disables those three paths and local setup. A fresh OIDC-only installation can skip local administrator creation. The optional MCP consent screen still requires a local administrator password on its separate origin.

Sign out ends the Degitide session. Authelia keeps its own session. Degitide discards provider tokens and stores sessions in memory until sign-out, server restart or ID token expiry, with a one-hour maximum. Run one app instance.

For recovery, restrict access to the server first, remove all `DEGITIDE_OIDC_*` settings and recreate the app. If a local administrator exists, sign in with that password. Otherwise complete local setup privately before restoring remote access.
