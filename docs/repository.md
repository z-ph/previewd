# Connect a repository

## 1. Add the webhook

In the repository, open *Settings > Webhooks > Add webhook*:

| Field        | Value |
| ------------ | ----- |
| Payload URL  | `https://<WEBHOOK_HOST>/webhook`, as printed by the installer |
| Content type | `application/json` |
| Secret       | `PREVIEWD_WEBHOOK_SECRET` from `deploy/.env` |
| Events       | *Let me select individual events*, then *Pull requests* and *Issue comments* |

The repository must be listed in `PREVIEWD_REPOS`. Comments are only needed to
approve [pull requests from forks](#pull-requests-from-forks).

## 2. Create the label

Create a label named `preview` (or the value of `PREVIEWD_LABEL`). Adding it to
a pull request deploys the preview. Removing it, or closing or merging the pull
request, deletes the preview.

## 3. Add `.preview/compose.yml`

This is a normal Compose file plus one section, `x-preview`:

```yaml
services:
  web:
    build: ..            # paths are relative to .preview/
    environment:
      DATABASE_URL: postgres://postgres:preview@db/postgres
    depends_on:
      db: {condition: service_healthy}

  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_PASSWORD: preview
    healthcheck:
      test: [CMD, pg_isready, -U, postgres]
      interval: 5s

x-preview:
  expose:                # required
    service: web
    port: 3000
  init:                  # optional
    service: web
    command: npm run seed
```

- `expose` is the service and container port that get the public address.
- `init` runs once inside a running service, after the first successful start.
  Use it to seed a database. A string runs with `sh -c`, a list as it is.

previewd reads the file from the pull request's branch, so a pull request can
change its own preview. Check the file before you push:

```sh
docker compose -f .preview/compose.yml up --build
```

[examples/node-postgres](../examples/node-postgres) is a complete application.

## Pull requests from forks

Anyone can open a pull request from a fork, and its code would run on your
machine. With `PREVIEWD_ALLOW_FORKS=false`, the default, previewd never deploys
them. With `true`, it deploys only commits that a maintainer approved. This
needs the webhook event *Issue comments*, and the account that owns
`PREVIEWD_GITHUB_TOKEN` needs write access to the repository: GitHub tells only
such accounts who may approve.

1. Add the label. previewd comments that the newest commit is not approved.
2. Review that commit, including `.preview/` and the Dockerfiles.
3. Comment the command that previewd shows, with the complete commit id and
   nothing else in the comment:

   ```text
   /preview 3c1f0a9b8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a
   ```

previewd runs exactly that commit. When the author pushes again, the approved
commit stays up until you approve a newer one. Compare the id with the commit
you reviewed: previewd's comment always shows the newest.

Only comments by people with write access to the repository count, not those of
bots. Removing the label or closing the pull request also removes the approval.

## When is a preview ready?

previewd waits until every service runs and every health check passes, at most
ten minutes. Give the exposed service a health check; without one the comment
can appear before the application answers. A service that runs once and exits,
such as a migration, must be a dependency with the condition
`service_completed_successfully`.

If a deployment fails, the comment shows the end of the output. The previous
version, if there is one, stays up where possible.

Volumes survive new commits and are deleted with the preview.

## What the file may not use

The branch is not trusted, so previewd accepts a fixed list of Compose keys.
The comment on the pull request names everything it refuses.

| Not allowed | Instead |
| ----------- | ------- |
| `ports`, `network_mode`, external networks | Only `x-preview.expose` is public. Services reach each other by name. |
| Host directories in `volumes` | Named volumes, or copy the files in the Dockerfile. |
| `privileged`, `cap_add`, `devices`, `security_opt` | Not available. |
| `container_name`, `hostname`, custom names for networks and volumes | Remove them: every preview needs its own. Services reach each other by service name. |
| `include`, `configs`, `secrets`, `extends` from other files | Put everything into the one file. |
| `mem_limit`, `cpus`, `deploy` | The operator sets the limits. |
| Paths outside the repository | Keep build contexts and `env_file` in the repository. |

Variables such as `${FOO}` are not filled in from the machine. Submodules and
Git LFS files are not included in the checkout.
