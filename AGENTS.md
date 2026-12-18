# NSGo Remote

A remote desktop on NSGo: a Go library and the NSGo Remote app, a client whose desktop builds carry the server behind a setting, over a connection the user's own channel carries. Read [ARCHITECTURE.md](ARCHITECTURE.md) before coding, the relevant subjects, and [docs/requirements.md](docs/requirements.md) before changing scope.

## Principles

- Treat [NSGo](https://github.com/nsgo-dev/nsgo) as the platform: follow its `AGENTS.md` principles for Go code, purego and documents. Never fork it; propose what the project needs from it as an NSGo issue.
- Get video encoding and decoding from [NSGo Media](https://github.com/nsgo-dev/nsgo-media); propose what the codec package lacks as an issue there, never copy its FFmpeg binding.
- Never add networking beyond the stream the user gives: no discovery, relays, accounts or encryption.
- Never leave a server's display changed: any code that sets a mode journals the old one first.
- On Android, stop and ask before any work that needs FFmpeg, a Surface or large data through NSGo's pipes.
- Mark unbuilt designs as goals; never document them as existing behavior.

## Working with the user

- Never create sub-Agents or Git worktrees; work directly in the current checkout.
- Confirm before adding a dependency, changing the protocol's compatibility or choosing an answer the documents leave open.
- Test Windows servers through `ssh pc` and Linux through `ssh linux`; say which machines a change was checked on.
- Commit or push only when the user asks, or as an issue's draft pull request asks.

## Verification

Run the build, check and test commands in [README Development](README.md#development) before handing off, and the platform tests of what you changed on a real machine.

## Documentation

- Update a document only when a fact its reader needs changes, and keep it within its budget; check its size after editing it.
- Avoid labels and descriptions that restate a heading or value; let the layout explain.
- Write only what code and comments cannot show: purpose, boundaries and reasons, not names, fields, defaults or step-by-step behavior.
- Record completed user-visible outcomes as one-sentence bullets of at most 120 characters in a kebab-case fragment under [changelog.d/](changelog.d/README.md), crediting each pull request's author, such as `(#12 by @alice)`. Never edit `CHANGELOG.md` outside a release.
- Track planned work in GitHub Issues, never in a roadmap file.
- Repair documents you touch instead of only appending to them.
- Keep `README.md` and `docs/readme/README.zh-CN.md` equivalent; everything else, including code comments, is English.
- Keep documentation on the code branch and reconcile it during merges.
