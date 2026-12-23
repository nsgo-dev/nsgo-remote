# NSGo Remote

A remote desktop on NSGo: a Go library and the NSGo Remote app. Read [ARCHITECTURE.md](ARCHITECTURE.md) before coding, then the relevant subjects, and [docs/requirements.md](docs/requirements.md) before changing scope.

## Principles

- Treat [NSGo](https://github.com/nsgo-dev/nsgo) as the platform: follow its `AGENTS.md` principles for Go code, purego and documents. Propose what the project needs from it as an NSGo issue.
- Get video encoding and decoding from [NSGo Media](https://github.com/nsgo-dev/nsgo-media). Propose what its codec package lacks as an issue there, and never copy its FFmpeg binding.
- Never add networking beyond the stream the user gives: no discovery, relays, accounts or encryption.
- Never leave a server's display changed: any code that sets a mode journals the old one first.
- On Android, stop and ask before any work that needs FFmpeg, a Surface or large data through NSGo's pipes.
- Mark unbuilt designs as goals; never document them as existing behavior.

## Working with the user

- Never create sub-Agents or Git worktrees; work directly in the current checkout.
- Confirm before adding a dependency, changing the protocol's compatibility or choosing an answer the documents leave open.
- Commit or push only when the user asks, or as an issue's draft pull request asks.

## Verification

- Run the check and test commands in [README Development](README.md#development) before handing off.
- After changing a platform backend, also run its [tests on a real desktop](ARCHITECTURE.md#verification), and say which machines you used. Reach Windows through `ssh pc` and Linux through `ssh linux`.

## Documentation

- Update a document only when a fact its reader needs changes.
- Write only what code and comments cannot show: purpose, boundaries and reasons, not names, fields, defaults or step-by-step behavior.
- Avoid labels and descriptions that restate a heading or value; let the layout explain.
- Keep each document within its budget, and check its size after editing: 4 KiB for this file, 12 KiB for `ARCHITECTURE.md`, 16 KiB for the others.
- Repair documents you touch instead of only appending to them.
- Record user-visible outcomes as fragments under [changelog.d/](changelog.d/README.md), never in `CHANGELOG.md` outside a release.
- Track planned work in GitHub Issues, never in a roadmap file.
- Keep `README.md` and `docs/readme/README.zh-CN.md` equivalent; everything else, including code comments, is English.
- Keep documentation on the code branch and reconcile it during merges.
