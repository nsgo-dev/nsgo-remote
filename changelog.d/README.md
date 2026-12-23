# Changelog fragments

Each pull request with a user-visible change adds a kebab-case Markdown file here, such as `keep-caret-after-paste.md`, instead of editing `CHANGELOG.md`. A release rewrites `CHANGELOG.md` from these fragments and deletes them.

```markdown
### Fixed

- Keep the caret after a paste on Linux. (#12 by @alice)
```

- Use only the `###` headings `Added`, `Changed`, `Deprecated`, `Removed`, `Fixed` and `Security`.
- Write one sentence of at most 120 characters per bullet, saying what changed for the user and not how.
- End a bullet with its issue and pull request numbers and their authors, maintainers included.
- Extend the fragment of the same capability instead of adding another.
- Until the first release, describe what will ship and fold fixes into the capability they shape.
