# Routes

Caddy terminates HTTPS for the host's domains and forwards each route to a port in an installed stack. You own every route on the **Routes** page in the dashboard; a stack only suggests routes. On a NixOS-managed host, domains, routes, tunnel settings and sign-in are read-only (`409 managed_by_nixos`).

## Domains

Configure the host's domains in **Settings › Domain**. Caddy serves one wildcard site (`*.<domain>`) per domain. The host does not run LAN DNS, so point your domains at the host in your router, local DNS server or public DNS.

The first domain in the list is the primary domain. It serves the dashboard at `<dashboard_label>.<primary>` (default `homelab`), receives the plain HTTP (`:80`) redirect to that HTTPS address, and sets `HOMELAB_DOMAIN` inside stacks. Use **Make Primary** to promote another domain. Removing the primary moves the dashboard to the next domain, or back to plain HTTP when no domains remain. A domain still used by any route cannot be removed until its routes are moved or deleted.

Each domain gets its own wildcard certificate, either through DNS-01 (Cloudflare, Porkbun, DuckDNS or Route 53, with an optional ACME contact email and AWS region for Route 53) or from Caddy's own local authority (`tls internal`) when no DNS provider is set. DNS credentials are sealed to the host's age key and never displayed again. Certificates from Caddy's local authority are not trusted by browsers unless you trust that CA or reach the route through a published Cloudflare tunnel.

## WireGuard VPN endpoint

In **Settings › Network › VPN**, enable **Dynamic DNS** to use the Dynamic DNS name and **Listen Port** in WireGuard device configurations.
Dynamic DNS requires a primary domain with a DNS provider and credentials. The dashboard hides **Public Endpoint** while Dynamic DNS is enabled.

With Dynamic DNS disabled, enter a hostname or IP address and port in **Public Endpoint**, such as `vpn.example.com:51820`.
The host retains that value for use when Dynamic DNS is disabled again. Existing configurations on devices keep their original endpoint until you update them.

## Host routes

A host route pairs a name (`<label>.<domain>`, on one of the host's configured domains) with a target stack, a TCP port and an optional request body limit (such as `500MB` or `50GB`). Two routes cannot share the same `<label>.<domain>`, while two routes may point at the same stack and port. The dashboard's hostname on the primary domain and the sign-in gate label (`signin` by default) in every domain are reserved. Routes target installed stacks only, not arbitrary LAN addresses.

Each `grants.routes` entry in a stack's manifest is a suggestion. When you approve a stack, the host creates a route on the primary domain for each approved, non-declined suggestion, using the first label of the grant's `host`. If that name is taken by another route, the dashboard or the sign-in gate, the host chooses the next free numbered label (`photos2`, `photos3`, up to `999`).

Your edits take precedence over stack updates. On **Routes** you can rename a route, move it to another domain, change its port or body limit, add a route or remove one:

- Adding a route can target any port declared in the stack's approved manifest route grants.
- Opening a port the manifest does not declare requires editing the manifest and rebuilding the stack.
- Removing a suggested route declines its grant so the next check or update does not recreate it.
- Re-approving a declined route grant on the stack's **Network & Grants** tab seeds the route again.
- A new route suggestion in a stack update waits for grant approval before a route is created.
- When an update drops a suggestion from the manifest, the route stays in place and is flagged `no longer suggested`.

Routes targeting a stopped stack are omitted from Caddy and shown as `stopped` until the stack starts again. Removing a stack deletes its routes. After renaming, moving or removing a suggested route on a running stack, the dashboard prompts you to restart the stack so its apps read the updated address.

## Publish through the Cloudflare tunnel

Connect the tunnel connector in **Settings › Cloudflare Tunnel** through Cloudflare login or by pasting `cloudflared` credentials. Once connected, turn **Publish** on for individual routes on **Routes**. The dashboard itself is never published.

When connected through Cloudflare login, **Publish** works only on routes whose domain is the approved Cloudflare zone or a subdomain of it, and the host creates or overwrites each published route's CNAME record automatically. When credentials are pasted manually, the zone is unknown and you add DNS records at Cloudflare by hand.

`cloudflared` sends each published route to local Caddy on port 443 using the route's own hostname. For a domain using Caddy's local authority, the host copies Caddy's public root CA to `/var/lib/homelab/cloudflared/caddy-root.crt` and passes it as `caPool` so TLS is verified without `noTLSVerify`.

Under **Advanced** in the route editor when **Publish** is on, **Open to Anyone** marks a route as reachable without Cloudflare Access on purpose and clears the open warning. **Tunnel Path** takes a regular expression so only matching paths are published (empty publishes every path).

Every 5 minutes, and on demand via **Check Again**, the host probes each published hostname anonymously from outside to check Cloudflare Access. A route reachable without Access shows an `open` warning until you protect it in Cloudflare Access or mark it **Open to Anyone**.

Earlier releases kept a separate tunnel route list in **Settings › Cloudflare Tunnel**. On update, each legacy tunnel route moves onto a host route with **Publish** on, adding its domain with Caddy's local authority if absent and merging multiple paths for the same hostname into one regular expression. A legacy route whose target matches no host route (or conflicts with another target) is skipped and reported in a host notification so you can recreate it on **Routes**.

## Sign-in

The host can guard routes behind one OpenID Connect (OIDC) provider running as a stack (such as `stack-pocket-id` or `stack-authelia`). The gate is `oauth2-proxy`, run by the Live Extension in its own unprivileged unit (`homelab-signin.service` on `127.0.0.1:4180`). Caddy serves the gate at `signin.<domain>` in each domain that has a sign-in route. You can change the gate label in **Settings › Sign-in**; that label is reserved in every configured domain and cannot match the dashboard label.

On every route with **Require Sign-in** on, Caddy strips `X-Forwarded-User`, `X-Forwarded-Email` and `X-Forwarded-Groups` from the client and checks `/oauth2/auth` on the gate. Unauthenticated visitors are redirected to `https://<gate>.<domain>/oauth2/start` and through the OIDC provider. Any user the provider authenticates passes the gate; restrict access on the client inside the provider if you need per-user limits. Sessions last 30 days (`720h`), scoped per domain, and refresh against the provider every hour (`1h`).

Under **Advanced**, **Bypass Paths** takes a regular expression (such as `^/api(/|$)`) for paths that skip sign-in, for mobile apps or API clients that use their own keys. Client `X-Forwarded-*` headers are still stripped on bypassed paths.

Limits of the sign-in gate:

- **Require Sign-in** and **Publish** exclude each other on a route; published routes use Cloudflare Access.
- The provider's own route cannot require sign-in and cannot be removed while configured as the provider.
- When `homelab-signin.service` is down, the gate fails closed with a `5xx` error (`502`) and never reaches the app.
- The dashboard keeps its own password and never uses the sign-in gate.
- One host provider stack is supported; app-level OIDC, group rules and external providers are outside the gate.

### Setup with Pocket ID

On a fresh host with `home.example.com`:

1. In **Settings › Domain**, add `home.example.com` with a DNS-01 provider or Caddy's local authority.
2. On **Stacks**, add `github:homelab-ngx/stack-pocket-id` and set `APP_URL` and `ENCRYPTION_KEY` on its **Settings** tab.
3. Approve the stack's grants (route `auth` to port `1411`) and start it.
4. Open `https://auth.home.example.com/setup` and create the admin account and passkey.
5. In Pocket ID's admin pages, add a confidential OIDC client with callback `https://signin.home.example.com/oauth2/callback`.
6. Open **Settings › Sign-in**, pick `auth.home.example.com` as the provider route, paste Client ID and Client Secret, and apply.
7. Check that the gate status shows `Running`.
8. On **Routes**, turn **Require Sign-in** on for a route without **Publish**, and add any **Bypass Paths** under **Advanced**.
9. Open **Settings › Sign-in** and confirm every listed callback URL is registered on the Pocket ID client.
10. Open the route in a private browser window; it goes to `signin.home.example.com`, then Pocket ID, then back.

In step 2, set `APP_URL` to `https://auth.home.example.com` and `ENCRYPTION_KEY` to the output of `openssl rand -base64 32`. In step 5, leave Public Client off and add one callback URL per domain that has sign-in routes (`https://<gate>.<domain>/oauth2/callback`). The **Callback URLs** list on **Settings › Sign-in** populates each domain once at least one route on that domain requires sign-in.

`APP_URL` in Pocket ID must match its route's address. If you rename that route or move it to another domain, update `APP_URL` and restart the stack; Pocket ID binds passkeys to `APP_URL`, so changing it invalidates existing passkeys.

## For stack authors

Use a single lower-case label in `grants.routes[].host` (such as `"photos"`), not a full hostname. Full hostnames stay accepted within manifest `1.x` and keep their grant key, but the host uses only their first label when seeding a route, and `homelab stacks fmt` and `homelab stacks build` warn about them.

For each suggested route that exists on the host, the host writes `HOMELAB_URL_<LABEL>` to `/run/secrets/HOMELAB_URL_<LABEL>` and `/run/secrets/env`. `<LABEL>` is the manifest's first label in upper case with `-` replaced by `_` (so `ha-bridge` becomes `HOMELAB_URL_HA_BRIDGE`). The value is the route's real `https://` address (such as `https://pics.example.net`) even after the operator renames it or moves it to another domain. The host refreshes these files on route changes and flags the stack as needing a restart. Operators cannot set or delete `HOMELAB_URL_*` variables by hand (`409 builtin_variable`).

`HOMELAB_URL_<LABEL>` is absent when:

- the host runs an older release that predates host routes;
- the operator declined or removed the suggested route;
- the host has no configured domain yet;
- the route was added by the operator instead of suggested by the manifest;
- the manifest declares a variable of the same name (the stack's declaration takes precedence).

Read `HOMELAB_URL_<LABEL>` with a fallback to `https://<label>.$HOMELAB_DOMAIN` so the stack still works on older hosts:

```sh
url=""
if [ -s /run/secrets/HOMELAB_URL_PHOTOS ]; then
  url=$(cat /run/secrets/HOMELAB_URL_PHOTOS)
elif [ -s /run/secrets/HOMELAB_DOMAIN ]; then
  url="https://photos.$(cat /run/secrets/HOMELAB_DOMAIN)"
fi
```
