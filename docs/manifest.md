# Manifest format and compatibility

Each stack repo has a `homelab-stack.json` file that declares the stack's services, grants, variables, backup directories and health check. Starting with version `"1.0"`, the manifest format follows a compatibility promise.

A repo can hold several stacks, each in a directory with its own `homelab-stack.json` and `flake.nix`. Add one with nix's `dir` parameter (`github:owner/repo?dir=stacks/immich`, `git+https://host/path?ref=main&dir=stacks/immich`) or by pasting the directory's GitHub page (`https://github.com/owner/repo/tree/main/stacks/immich`; the part after `tree/` up to the next `/` is read as the branch, so a branch with a `/` in its name needs the `dir` form). The host fetches the whole repo, so the flake can import files outside its directory. Icon file paths in the manifest are relative to the directory and cannot leave it. Every commit to the repo is an update for each of its stacks, and a private repo needs one deploy key for all of them. Fork in the dashboard is refused for such a stack: copy the repo yourself and add the copy's directory.

The JSON Schema is published at `https://homelab-ngx.com/schema/stack-1.json` and embedded in the daemon at `GET /api/stacks-manifest-schema`. Every field in the schema carries an `x-since` annotation naming the `1.x` minor that added it.

## Version numbers

A manifest version is a `"major.minor"` string, such as `"1.0"` or `"1.2"`. A string avoids JSON number ambiguity where `1.10` and `1.1` would decode to the same value.

The daemon checks the major version and reads every field it knows. You do not need to track minor numbers by hand: `homelab stacks fmt` formats the file and sets `"version"` to the lowest `1.x` minor that defines every field and rule the manifest uses.

Within `1.x`, an older daemon reads every field it knows and ignores fields added in a later minor at any depth, including a manifest whose minor is newer than its own. What it ignores has no effect on that host, and the daemon logs the ignored fields once per stack and check. Hosts on `v0.6.16` or older predate this change and still refuse unknown fields. `homelab stacks fmt`, `homelab stacks build`, draft checks and the JSON Schema warn on or flag unknown fields so typos are still caught while authoring.

## A newer manifest

The newest `1.x` minor a host reads is the `x-minor` of the schema it ships. A manifest that declares a newer minor is still read, as above, when it passes this host's rules. When it fails them, or uses a value this host cannot decode, the host refuses it with the code `manifest_too_new`, naming the version the manifest declares and the version the host reads. Update the host to a release that reads that version.

## Stored manifests

A host checks a manifest once, when it comes in: when a stack is added or fetched, a draft is checked or built, or `homelab stacks fmt` or `homelab stacks build` runs. When a stack is added or fetched, the host stores the manifest with its minimum version, the lowest `1.x` minor that defines every field and rule it uses. The stacks lock keeps that version too, as `min_version`.

The host reads a stored manifest as it was accepted, without checking it again, while its minimum version is at most the version the host reads. A manifest stored before `min_version` existed counts as `1.0`. One with a newer minimum version, after the host went back to an older release, is checked in full against that release's rules. A lock entry is read the same way when the lock is restored.

A stack whose stored manifest fails that check, or cannot be decoded, is an invalid stack. It is listed with the code `manifest_too_new` or `manifest_unreadable`, is not started when the host boots, and start, update and approve answer that code. You can still remove it, and its backup directories stay backed up while its manifest decodes. Every other stack works as before. Updating the host to a release that reads the manifest makes the stack valid again.

## What stays compatible within 1.x

Every `1.x` release reads every earlier `1.x` manifest with the same meaning. Upgrading the host never asks the operator to re-approve an existing stack or drops a declined grant or disabled service.

Changes allowed within `1.x` (bumping the minor to `1.1`, `1.2`, and so on):

- Add an optional field whose absence keeps the existing behavior.
- Add a new value to an enum or relax a validation rule.
- Change display wording without changing grant keys, variable names, backup directory keys or unit names.

Changes refused within `1.x`:

- Remove or rename a field, or change its JSON type.
- Make an optional field required, or reject a manifest that earlier `1.x` releases accepted.
- Change the meaning or default value of an existing field.
- Change how grant keys, variable names, backup directory keys or unit names are derived.

There is one exception: a security fix may reject a value that threatens the host even within `1.x`. The new rule applies when a manifest comes in, so an installed stack keeps running on the manifest it was approved with, and its next update with that value is refused. The release notes state what stopped working and why.

## How this is checked

Three checks in `make verify` guard the `1.x` contract:

- `TestManifestSchemaCompatibility` compares `apps/core/internal/stacks/manifest.schema.json` against the latest released snapshot in `apps/core/internal/stacks/testdata/schemas/`.
- `TestV1ManifestCorpus` parses every manifest in `apps/core/internal/stacks/testdata/manifests/1/` and verifies its grants, services, health units, variables and backup directories.
- `scripts/corpus-check` fails if an existing file in either directory is modified, renamed or deleted; only additions are allowed.

## Minor versions

- `"1.0"`: the base format (stack identity, services, grants, variables, added directories, backup and health).
- `"1.1"`: optional `description` on the stack, and optional `description` and `upstream` on `services[]` (200 bytes, one line; `https://` without user info).
- `"1.2"`: `grants.ports` accepts host port `53` (TCP and UDP); loopback CIDRs (`127.0.0.0/8`) are refused in `grants.ports[].from` and port forwarding skips loopback traffic so a stack cannot shadow the host's own resolver.
- `"1.3"`: optional `scratch`, directories for files nothing keeps: `[{ "path": "/var/cache/transcode", "min_mb": 1024, "max_mb": 8192 }]`. At each start the host makes each one a tmpfs of its own, sized from what its memory profile lends (at most `max_mb` MiB, and only when it can lend `min_mb`), or a directory on disk beside the stack's root. Either way the directory starts empty and is never backed up. A host older than 1.3 ignores the field, so the directory is part of the stack's root there.
- `"1.4"`: optional `backup.after` (a `.service` unit started and waited for after the stack's snapshots finish, whether they succeeded or failed) and `backup.restored` (a `.service` unit started once after a restore, once the stack is running). Each must name an unmasked unit in the stack's built system; a host older than 1.4 ignores them.

## Deprecating a field

A field that is replaced in `1.x` is marked deprecated in `manifest.schema.json` and the release notes, and `homelab stacks fmt` stops emitting it where the replacement covers it. The daemon keeps reading the deprecated field with its original meaning for the rest of `1.x`. A deprecated field is only removed in a new major version.

## Moving to version 2.0

Raising the major version to `"2.0"` is reserved for changes that cannot be made additively. If a `2.0` format is introduced:

- The daemon reads both `1.x` and `2.x` for at least 12 months.
- `homelab stacks migrate` rewrites `1.x` manifests to `2.0` without asking hosts for new grants.
- Hosts running a `1.x` stack show a warning for at least 3 months before `1.x` reading is removed.

## Legacy integer versions (1 to 15)

The older integer manifest versions (`1` to `15`) predate this promise and are no longer read. Release `v0.6.13` was the last release to read them and ship `homelab stacks migrate` to convert them to `"1.0"`.
