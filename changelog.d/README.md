# Changelog fragments

Each pull request with a change users notice adds its own kebab-case file here, such as `windows.md`, instead of editing `CHANGELOG.md`. A release rewrites `CHANGELOG.md` from the fragments and deletes them.

```markdown
### Fixed

- Keep the pet in place after waking from sleep. (#12 by @alice)
```

- Use only the Keep a Changelog headings `Added`, `Changed`, `Deprecated`, `Removed`, `Fixed` and `Security`, at `###`.
- Write one short sentence per bullet, at most 120 characters, stating what changed for users, not how.
- End each bullet with its issue and pull request numbers and their authors.
- Extend an existing fragment for follow-up work on the same capability instead of adding another.
