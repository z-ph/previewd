# Example: Node.js and PostgreSQL

A guestbook with one web service and one database. To try it with previewd,
make this directory the root of a repository:

```sh
cp -r examples/node-postgres my-guestbook && cd my-guestbook
git init && git add . && git commit -m "Guestbook"
```

Push it to GitHub, [connect the repository](../../docs/repository.md), open a
pull request and add the `preview` label.

[`.preview/compose.yml`](.preview/compose.yml) shows the parts most previews need:

- `build: ..` builds the branch: paths are relative to `.preview/`.
- Services find each other by name: the app connects to `db`.
- Health checks tell previewd when the preview is ready.
- `x-preview.expose` names the service and port that get the public address.
- `x-preview.init` seeds the database once, after the first start.
