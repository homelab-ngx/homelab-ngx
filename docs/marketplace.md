# Marketplace format

A marketplace is a public git repository with a `marketplace.json` at its root. The file lists stacks, each a repository or a directory of one, and is kept by hand. The host reads it, then reads each listed stack's own `homelab-stack.json` and makes the stack's search entry from it with the same rules it applies when a stack is added. Nothing in either repository is evaluated, and a marketplace needs no workflow or generator.

The JSON Schema is published at `https://homelab-ngx.com/schema/marketplace-2.json` and embedded in the daemon at `apps/core/internal/marketplace/marketplace.schema.json`.

## marketplace.json

```json
{
  "$schema": "https://homelab-ngx.com/schema/marketplace-2.json",
  "version": "2.0",
  "stacks": [
    { "source": "github:homelab-ngx/stack-immich", "featured": true },
    { "source": "github:homelab-ngx/stack-arr" },
    { "source": "git+https://codeberg.org/someone/stack-x?ref=stable" },
    { "source": "github:someone/stacks?dir=apps/paperless" },
    { "path": "stacks/freshrss" }
  ]
}
```

Each entry has either a `source` or a `path`, and may set `featured`:

- `source` is `github:owner/repo[/branch][?dir=path]` or `git+https://host/path` with an optional `?ref=branch` and `dir=path`.
- `path` is a directory of the marketplace's own repository, such as `stacks/freshrss`.
- `featured: true` puts the stack's apps first in search, with a Featured badge.

A stack in a directory has its `homelab-stack.json` in that directory, and the host reads it there. A `path` entry is read from the branch the marketplace was added with, at that branch's newest commit, the same as any other stack. The host stores it as the marketplace's source with `?dir=`, so `{ "path": "stacks/freshrss" }` in `github:someone/market` lists `github:someone/market?dir=stacks/freshrss`. Two directories of one repository are two stacks.

A marketplace itself is a whole repository: adding one by a directory's address is refused.

The file has no name of its own. The host names a marketplace after its source (`owner/repo` on GitHub, `host/path` elsewhere).

## Validation

The host reads index version `2.x` and ignores fields it does not know, at every level, so a newer `2.x` file does not break an older host.

The whole file is refused when it is over 1 MiB, is not valid JSON, has a major version other than 2, has no `stacks` array, or lists more than 1000 stacks. The host then keeps the stacks it read last time.

A single entry is dropped and counted as skipped when it is not an object, has both or neither of `source` and `path`, has a `source` that is not valid, names a stack already listed, reads it over ssh or from a local directory, or names its host by a private or local address. A `path` is dropped when it is empty, starts with `/`, or has a `.` or `..` part. A stack is already listed when an earlier entry names the same repository and directory, on any branch.

## Public repositories only

The host fetches over https with git: a shallow fetch of the newest commit, without file contents, then the one file it needs. It uses no token and no deploy key, and follows no redirect. A private marketplace, or a private stack in a public one, fails to fetch and shows that. Nothing is copied into the Nix store.

## How a host reads the stacks

A host starts with `github:homelab-ngx/marketplace` and accepts up to 20 marketplaces. Each refreshes every 24 hours, and on demand. When a stack could not be fetched, the next refresh comes after an hour. A refresh reads `marketplace.json` and then each listed stack's `homelab-stack.json` at its newest commit, four at a time. A stack whose commit has not changed since the last refresh is not fetched again.

The stack's entry comes from its manifest:

- Its apps are the services with a description. A service grouped under another's `with` is part of that app.
- A service with no label shows its unit name without `.service`.
- An icon is a dashboard-icons slug or an `https://` URL. The host downloads URL icons itself, so the browser loads no third-party address.
- An icon that is a file in the repository shows the first service's slug instead, or the generic icon.

## A stack that cannot be added

Every listed stack shows in search. A stack that fails one of these checks shows why, and cannot be added from search:

- `fetch_failed`: the repository could not be fetched. The entry read last time, if any, stays.
- `no_manifest`: the repository has no `homelab-stack.json` at its root, or in the stack's directory.
- `invalid_manifest`: the manifest breaks one of this host's rules.
- `manifest_too_new`: the manifest needs a newer host.

## Adding a stack from search

A marketplace only lists stacks. Adding a stack from search fetches the stack's own repository at its newest commit and shows its manifest's services and grants for approval. Removing a marketplace does not touch installed stacks, and stack updates come only from each stack's own repository.
