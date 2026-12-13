# Connect a repository

You need the address of a previewd server and its token, `PREVIEWD_TOKEN` in
`deploy/.env` on that machine. The server needs no change.

## 1. Save the token

In the repository, open *Settings > Secrets and variables > Actions* and add a
secret named `PREVIEWD_TOKEN`. For several repositories of an organization, use
one organization secret.

Everybody who can push a branch to the repository can get hold of the token, as
with any secret of a workflow. It is valid for all previews on that server, also
those of other repositories. People who do not trust each other need separate
servers.

## 2. Add the workflow

`.github/workflows/preview.yml`:

```yaml
name: preview
on:
  pull_request:
    types: [labeled, unlabeled, synchronize, reopened, closed]
permissions:
  contents: read
  pull-requests: write
jobs:
  preview:
    if: contains(github.event.pull_request.labels.*.name, 'preview') || github.event.label.name == 'preview'
    runs-on: ubuntu-latest
    steps:
      - uses: z-ph/previewd@v1
        with:
          server: https://previewd.preview.example.com
          token: ${{ secrets.PREVIEWD_TOKEN }}
```

Create the label `preview`. Adding it to a pull request deploys the preview.
Removing it, or closing or merging the pull request, deletes the preview.

| Input | Default | Meaning |
| ----- | ------- | ------- |
| `server` | | Address of the server. Required. |
| `token` | | `PREVIEWD_TOKEN` of the server. Required. |
| `label` | `preview` | Another label. Change it in the `if` line too. |
| `allow-forks` | `false` | See [Pull requests from forks](#pull-requests-from-forks). |

GitHub does not run the workflow for pull requests that conflict with their base
branch. Their preview stays as it is until the conflict is resolved, and goes
away at the latest when it [expires](#when-is-a-preview-ready).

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

The file comes from the pull request's branch, so a pull request can
change its own preview. Check the file before you push:

```sh
docker compose -f .preview/compose.yml up --build
```

[examples/node-postgres](../examples/node-postgres) is a complete application.

## Pull requests from forks

Anyone can open a pull request from a fork, and its code would run on the
server. The workflow above ignores them. To deploy commits that a maintainer
approved, change it in three places:

```yaml
on:
  pull_request_target:                 # 1. instead of pull_request
    types: [labeled, unlabeled, synchronize, reopened, closed]
  issue_comment:                       #    and this
    types: [created]
# ...
    if: >-                             # 2. the third line is new
      contains(github.event.pull_request.labels.*.name, 'preview') || github.event.label.name == 'preview' ||
      (github.event.issue.pull_request && startsWith(github.event.comment.body, '/preview '))
# ...
        with:
          allow-forks: true            # 3. new
```

With `pull_request`, GitHub gives no secrets to runs for pull requests from
forks. `pull_request_target` does, and always takes the workflow from the default
branch. The action only passes the sources on. Never add a step to this workflow
that checks out or runs code of the pull request: it could take the token.

In public repositories, GitHub
[blocks `pull_request_target`](https://docs.github.com/en/actions/reference/security/securely-using-pull_request_target#default-policy-for-pull_request_target)
unless a policy allows it. Create one in *Settings > Actions > Policies* for the
workflow `.github/workflows/preview.yml`, with the events `pull_request_target`
and `issue_comment`.

Then, for each pull request:

1. Add the label. A comment says that the newest commit is not approved.
2. Review that commit, including `.preview/` and the Dockerfiles.
3. Comment the command that is shown there, with the complete commit id and
   nothing else in the comment:

   ```text
   /preview 3c1f0a9b8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a
   ```

The server runs exactly that commit. When the author pushes again, the approved
commit stays up until you approve a newer one. Compare the id with the commit
you reviewed: the comment always shows the newest.

Only comments by people with write access to the repository count, not those of
bots. Removing the label or closing the pull request also removes the approval.

## Move to another server

Change `server` in the workflow and the secret `PREVIEWD_TOKEN`. Open pull
requests move with their next push, or when you remove and add the label again.
They start with empty volumes. The old server deletes its previews when nobody
has pushed to them for `PREVIEWD_EXPIRE_DAYS`.

## When is a preview ready?

previewd waits until every service runs and every health check passes, at most
ten minutes. Give the exposed service a health check; without one the comment
can appear before the application answers. A service that runs once and exits,
such as a migration, must be a dependency with the condition
`service_completed_successfully`.

If a deployment fails, the comment shows the end of the output and the job
fails. The previous version, if there is one, stays up where possible.

Volumes survive new commits and are deleted with the preview. A preview that
nobody pushed to for a week is deleted as well (`PREVIEWD_EXPIRE_DAYS` on the
server). Push, or remove and add the label, to get it back.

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
