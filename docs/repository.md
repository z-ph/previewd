# Connect a repository

## 1. Add the webhook

In the repository, open *Settings > Webhooks > Add webhook*:

| Field        | Value |
| ------------ | ----- |
| Payload URL  | `https://<WEBHOOK_HOST>/webhook`, as printed by the installer |
| Content type | `application/json` |
| Secret       | `PREVIEWD_WEBHOOK_SECRET` from `deploy/.env` |
| Events       | *Let me select individual events*, then only *Pull requests* |

The repository must be listed in `PREVIEWD_REPOS`.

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
| `container_name`, custom names for networks and volumes | Remove them: every preview needs its own. |
| `include`, `configs`, `secrets`, `extends` from other files | Put everything into the one file. |
| `mem_limit`, `cpus`, `deploy` | The operator sets the limits. |
| Paths outside the repository | Keep build contexts and `env_file` in the repository. |

Variables such as `${FOO}` are not filled in from the machine. Submodules and
Git LFS files are not included in the checkout.
