# Changelog fragments

Each pull request with a user-visible change adds a kebab-case Markdown file here, such as `keep-caret-after-paste.md`, instead of editing `CHANGELOG.md`. A release rewrites `CHANGELOG.md` from these fragments and deletes them.

A fragment holds only Keep a Changelog `###` headings (`Added`, `Changed`, `Deprecated`, `Removed`, `Fixed`, `Security`) and one-sentence bullets of at most 120 characters, each ending with its references and authors:

```markdown
### Fixed

- Keep the caret after a paste on Linux. (#12 by @alice)
```

Update an existing fragment when a change extends the same capability, instead of adding another.
