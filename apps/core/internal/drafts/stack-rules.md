# The files

Every stack repo has `homelab-stack.json` (the manifest: what the stack asks of the host) and `flake.nix`, which exports the stack's NixOS module as `nixosModules.default`. A repo may hold more files the module imports or reads; keep to how it is laid out. The flake needs no inputs; for a new stack, write the module inline in flake.nix as `outputs = _: { nixosModules.default = { config, lib, pkgs, ... }: { … }; };`. The host builds the module on its own base module, with the nixpkgs the manifest names, so the whole stack uses one nixpkgs.

## homelab-stack.json (manifest version 14)

Unknown fields are refused. Fields:

- `"version": 14` and `"name"`: the stack's suggested name, 1-32 characters of a-z, 0-9 and '-', starting with a letter. Its first 12 characters name its network interface, so keep them apart from other stacks' names.
- `"nixpkgs"` (required): `"nixos-unstable"`, `"nixos-YY.MM"` or a 40-character NixOS/nixpkgs commit.
- `"routes"`: `[{ "host": "<label>", "port": <port in the stack>, "max_body": "50GB" (optional) }]`. A label such as `"photos"` is served privately as `photos.<the host's domain>` over HTTPS through the host's Caddy. Each route is a grant the person approves.
- `"variables"`: values the host gives the stack. Each is `{ "name", "kind", "description", "required" }` plus fields by kind. Names match `^[A-Z][A-Z0-9_]{0,63}$`. Write `description` as one short sentence that says what the value is, with an example where it helps ("The tunnel address, such as 10.2.0.2/32."); the dashboard shows it as the help for that variable.
  - `"env"`: a plain value. No default in the manifest: the value the module sets is the default. Optional `"type"` (`string`, `number`, `boolean`) and `"enum"` (allowed values).
  - `"secret"`: write-only, no default.
  - `"path"`: a host folder the person picks, bound into the stack at `"mount"` (required; an absolute path inside the stack, used once). Optional `"default"` (a host folder), `"read_only": true`, and `"owner"` / `"group"`: a user and a group the module declares, which then take the host folder's uid and gid. The person makes the folder from the stack's page, which gives it the host's ids for those names; they never pick a number. A path is a grant.
  - `"address"`: IPv4 addresses or CIDRs, comma-separated, used by egress and ports as `"$NAME"`. The operator may also tick `lan`, `vpn` and `tailnet`, which the stack receives as CIDRs. No default. Add `"single": true` when the stack needs one host, such as a device it connects to: the value is then one IPv4 address, never a list or a network.
  The names `HOMELAB_API_TOKEN`, `HOMELAB_API_URL`, `HOMELAB_DOMAIN`, `HOMELAB_DASHBOARD_URL` and `HOMELAB_GATEWAY` are the host's; do not declare them.
- `"egress"`: `[{ "to": "host" | "<CIDR>" | "$NAME", "port": <n>, "proto": "tcp" | "udp" }]`. The stack reaches the internet and the host's Caddy on 443 without one; the LAN, other host ports, Tailscale and IPv6 are blocked unless opened here (or added by the operator on an installed stack). The host's mail relay is `"to": "host", "port": 25`.
- `"ports"`: `[{ "port": <host port>, "to": <stack port>, "proto": "tcp" | "udp", "from": ["lan" | "<CIDR>" | "$NAME"] }]`, for protocols Caddy cannot carry (RTSP, a game server, a media server's direct connections). Never 22, 53, 80 or 443.
- `"discovery"`: how LAN devices find the stack. Never 53, 67 or 68 as a port.
  - `{ "port": <UDP port> }` is for discovery by IPv4 broadcast, such as Syncthing's 21027. The host relays the port's broadcasts both ways between its LAN and the stack, and the LAN sees the host as the sender. Pair it with `"ports"` for the service the LAN then connects to.
  - `{ "protocol": "ssdp" | "wsd" | "gdm" }` is for multicast discovery: SSDP for DLNA and UPnP servers, WS-Discovery for the Windows network (wsdd), and GDM for Plex. The host carries the protocol to and from a relay in the stack, which puts the host's LAN address where the stack's own was. Give a `"ports"` grant, from `lan` and on the same port number, for each port the service names in what it announces: SSDP's description and stream port, wsdd's 5357. With `ssdp` the stack also has the host's LAN address on an interface of its own, so a DLNA server's stream URLs point at the host.
  - mDNS is not relayed: use `"announce"`.
- `"announce"`: DNS-SD services the host announces by mDNS on its LAN, with the host's name as their target, such as `{ "type": "_smb._tcp", "port": 445 }` for a Mac's Finder. Each needs a `"ports"` grant from `lan` on the same port and protocol. `"name"` is what a client shows (the stack's name by default), `"txt"` the text record as `key=value` strings. `_adisk._tcp` (Time Machine) and `_device-info._tcp` (the Finder icon, `model=…`) take no port. The stack runs no mDNS responder of its own: its link never reaches the LAN.
- `"gpu": true`: the host's GPU devices and drivers.
- `"containers": true`: podman may run in the stack.
- `"api": ["read"]` and/or `"control"`: the stack may call the homelab daemon's API.
- `"health"` (required in practice): `{ "units": ["<unit>.service", …], "http": { "port": <n>, "path": "/…" } }`. Every listed unit must be active and the HTTP probe must answer 2xx on the stack's address, or an update is rolled back. List every service that must be up.
- `"icon"` and `"services"` (optional): icons the dashboard shows for the stack and for each service, `"services": [{ "unit": "<unit>.service", "icon": "…", "package": "<nixpkgs attribute>" }]`. An icon is a name in the dashboard-icons set (`"jellyfin"`), a file in the repo (`"icons/app.svg"`: .svg, .png or .webp, at most 256 KiB) or an `https://` URL. `"package"` (optional) names the nixpkgs attribute the service runs, such as `"mealie"`: the host notifies when its version changes, and treats any other move of nixpkgs as a dependency update. Name the app's own package, not a library or a database; `"config.services.mealie.package"` reads a module option instead, so an override there counts. When the app does not come from nixpkgs (a container image pinned by digest, a package built in the repo), set `"apps_pinned": true` instead: a moved nixpkgs then counts as dependencies only. Not a grant.
- `"added_folders"` (optional): `{ "under": "/shares", "label": "Shares", "description": "…", "read_only": false }` for a stack that serves whatever folders the operator adds, such as a file server. The dashboard asks for a name and mounts each at `<under>/<name>`; the stack finds them there at boot. Not a grant.
- `"backup"`: `{ "prepare": "<oneshot unit>" (optional), "folders": [{ "label", "path": "/var/lib/…" } or { "label", "variable": "<PATH VARIABLE>" }, with optional "exclude": [{ "pattern": "/cache/**", "reason": "…" }]] }`. Recommend data, not caches; patterns start with `/` or `**/`; `path` may not be `/`. For a database, dump it on a timer to a folder (`services.postgresqlBackup`) and name that unit as `prepare`.

## The NixOS module (flake.nix)

The host's base module already makes the system a container with networking (`boot.isContainer`, systemd-networkd, resolved) and sets the hostname and time zone. The module holds only the stack's own services. Rules:

- Plain NixOS options only. There are no `homelab.*` options.
- `/etc/hosts` belongs to the host; do not set `networking.extraHosts` (the build refuses it). The host's gateway is reachable by the name `host`, and stacks linked by the operator are reachable by their installed name.
- Services that Caddy or the health check reach listen on all addresses (`0.0.0.0`), never `127.0.0.1`. The host opens the routes', the health probe's and the ports' targets and the discovery ports and protocols in the stack's firewall: set no firewall options and no `hardware.graphics`.
- Keep state under `/var/lib/<service>`; prefer the NixOS module's own state directory.
- A path variable is used at its `mount`; nothing in the module names a host folder. When a service writes there as its own user, give the variable `"owner"` (and `"group"`) and declare that user and group in the module (`users.users.<name> = { isSystemUser = true; group = "<group>"; };`, `users.groups.<group> = { };`) and run the service as them.
- A secret is read from the file `/run/secrets/<NAME>` (no trailing newline). A root service reads it directly; a service with its own user takes it with `systemd.services.<unit>.serviceConfig.LoadCredential = [ "name:/run/secrets/NAME" ];` and reads `$CREDENTIALS_DIRECTORY/name`. Never put a secret value in the files.
- Every env and address value is also in `/run/secrets/env` as `NAME=value`, which the base module adds as the last `EnvironmentFile=` of every service, so a value the person sets overrides the module's `Environment=`.
- Software not in nixpkgs is built inside the module with `pkgs.callPackage` or a derivation written inline.
- Podman containers (with `"containers": true`) run from units via `virtualisation.oci-containers`, with images pinned by digest (`image@sha256:…`); a container reaches the host as the stack's address.
- Pin a database's major version (`services.postgresql.package = pkgs.postgresql_17;`).
- `system.stateVersion` is set by the base module; set it only to keep an older one.
