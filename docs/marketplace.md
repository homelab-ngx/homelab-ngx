# Marketplace format

A marketplace is a git repository with a generated `homelab-marketplace.json` index at its root. The host fetches the repository with `nix flake prefetch`, reads only that file, and searches the cached index locally. Nothing in the repository is evaluated.

The JSON Schema is published at `https://homelab-ngx.com/schema/marketplace-1.json` and embedded in the daemon at `apps/core/internal/marketplace/marketplace.schema.json`.

## Index format

An index is version `"1.0"` and lists stacks in the order they appear in `sources.json`:

```json
{
  "$schema": "https://homelab-ngx.com/schema/marketplace-1.json",
  "version": "1.0",
  "stacks": [
    {
      "source": "github:homelab-ngx/stack-arr",
      "name": "arr",
      "version": "1.1",
      "description": "The arr apps for TV, films and music, with Usenet and indexers.",
      "icon": "sonarr",
      "services": [
        {
          "unit": "sonarr.service",
          "label": "Sonarr",
          "description": "Smart PVR for newsgroup and bittorrent users.",
          "upstream": "https://sonarr.tv",
          "icon": "sonarr"
        }
      ]
    }
  ]
}
```

The index has no top-level name or label. The host names each marketplace after its source (`owner/repo` for GitHub, `host/path` for a git URL), so an index cannot name itself.

Each stack entry holds its `source`, the manifest's suggested `name`, the manifest's `version`, and the optional `description`, `icon` and `services` copied from `homelab-stack.json`. Each service holds `unit` and optional `label`, `description`, `upstream` and `icon`. `package` is omitted because it is a Nix expression.

Icons in the index are dashboard-icons slugs only (`^[a-z0-9][a-z0-9-]{0,63}$`). The generator writes a manifest's slug or the default slug (stack name, or unit name without `.service`). Manifest icons that are `https://` URLs or repository files are dropped so a third-party index cannot make the dashboard fetch arbitrary URLs; a stack without a slug takes its first service's slug.

The index contains no commit hashes and no timestamps, so the file changes only when listed stack metadata changes.

## Compatibility and validation

The host checks the index major version (`1.x`) and ignores unknown fields at every level, so a newer `1.x` generator does not break an older host.

Validation runs in two levels.

The whole index is refused if it is over 2 MiB, is not valid JSON, has a major version other than 1, has a non-array `stacks` field, or lists over 1000 stacks.

A single stack entry is dropped and counted in `skipped` if it has a bad or `git+file://` source, over 64 services, an invalid name or version, a non-slug icon, a control character, an `upstream` that is not `https://` or includes user info, or a string past the manifest limit (40 bytes for a service label, 200 bytes for a description or upstream URL). A later `1.x` change that relaxes a rule costs an older host only those entries, not the whole index.

## Listing stacks in sources.json

Maintain `sources.json` at the root of the marketplace repository:

```json
{
  "stacks": [
    "github:homelab-ngx/stack-actual",
    "github:homelab-ngx/stack-arr"
  ]
}
```

`scripts/marketplace-index` maps each source to a shallow clone:

- `github:owner/repo` clones `https://github.com/owner/repo` at its default branch.
- `github:owner/repo/<ref>` clones that branch or tag; `<ref>` may contain slashes.
- `git+https://host/path` clones `https://host/path` at its default branch.
- `git+https://host/path?ref=<ref>` clones `https://host/path` at `<ref>`.

`git+ssh://` and `git+file://` sources are refused by the generator. Each stack repository must have a version `1.x` `homelab-stack.json` at its root.

When a source fails to clone, has no manifest, fails schema validation, or uses a major version other than 1, the script skips it and prints the reason to stderr. The script exits non-zero only when no stack could be written, so one broken stack does not freeze the rest of the index.

## Workflow to generate the index

Copy this workflow to `.github/workflows/index.yml` in your marketplace repository:

```yaml
name: index

on:
  push:
    branches: [main]
    paths:
      - sources.json
      - .github/workflows/index.yml
  schedule:
    - cron: '17 4 * * *'
  workflow_dispatch:

permissions:
  contents: write

jobs:
  index:
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    steps:
      - uses: actions/checkout@v4
      - name: Install check-jsonschema
        run: pipx install check-jsonschema
      - name: Generate homelab-marketplace.json
        run: |
          export PATH="$HOME/.local/bin:$PATH"
          curl -fsSL https://raw.githubusercontent.com/homelab-ngx/homelab-ngx/main/scripts/marketplace-index \
            | bash -s -- --skipped-file /tmp/skipped.txt
      - name: Commit the index when changed
        run: |
          if [ -n "$(git status --porcelain -- homelab-marketplace.json)" ]; then
            git config user.name 'github-actions[bot]'
            git config user.email '41898282+github-actions[bot]@users.noreply.github.com'
            git add homelab-marketplace.json
            git commit -m 'index: update homelab-marketplace.json'
            git push
          fi
      - name: Fail if any source was skipped
        run: |
          if [ -s /tmp/skipped.txt ]; then
            cat /tmp/skipped.txt >&2
            exit 1
          fi
```

When `check-jsonschema` is on `PATH`, `scripts/marketplace-index` validates every cloned `homelab-stack.json` against `https://homelab-ngx.com/schema/stack-1.json` and the generated `homelab-marketplace.json` against `https://homelab-ngx.com/schema/marketplace-1.json`. Pass `--no-schema` to run the script locally without `check-jsonschema`.

Commits made with the default `GITHUB_TOKEN` do not trigger the workflow again. If any source was skipped, the workflow still commits the stacks that succeeded and then fails the run so you see the skipped list in the log.

## Keep the repository small

A host fetches a marketplace with `nix flake prefetch`, which copies the entire repository tree into its Nix store on every new commit. Nothing caps the repository size apart from the 2-minute fetch timeout.

Keep a marketplace repository to `sources.json`, `homelab-marketplace.json`, `.github/workflows/index.yml`, `README.md` and `LICENSE`. Do not commit images, archives or stack files into a marketplace repository.

## How a host uses a marketplace

A host starts with `github:homelab-ngx/marketplace` and accepts up to 20 marketplaces. Marketplaces refresh every 24 hours after a successful fetch and can be refreshed on demand. If a refresh fails, the host keeps the last valid index and records the error.

Search runs on the host over the cached indexes, so it works offline and no query leaves the host. A marketplace fetched through a GitHub token file works like a stack; marketplaces behind SSH deploy keys are not supported.

A marketplace only lists stacks. Adding a stack from search fetches the stack's own repository at its newest commit and shows the real manifest's services and grants for approval. Removing or changing a marketplace does not touch installed stacks, and stack updates come only from each stack's own repository.
