// Entry point of the GitHub Action. It is the only file that reads the
// environment. Nothing here runs code of the pull request: the action works
// with secrets, so it only passes the sources on.
import { mkdtemp, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { setTimeout as sleep } from 'node:timers/promises'

import { converge } from './converge.mjs'
import { parseEvent } from './event.mjs'
import { GitHub } from './github.mjs'
import { Server } from './server.mjs'

const env = process.env
const input = (name) => (env[`INPUT_${name.toUpperCase()}`] ?? '').trim()
const required = (name, hint = '') => {
  const value = input(name)
  if (!value) throw new Error(`The input "${name}" is empty.${hint}`)
  return value
}

async function main() {
  const label = input('label') || 'preview'
  const payload = JSON.parse(await readFile(env.GITHUB_EVENT_PATH, 'utf8'))
  const event = parseEvent(env.GITHUB_EVENT_NAME, payload, label)
  if (!event) {
    console.log('This event is not about the preview.')
    return true
  }
  const dir = await mkdtemp(join(env.RUNNER_TEMP || tmpdir(), 'previewd-'))
  try {
    return await converge(event, {
      github: new GitHub({ api: env.GITHUB_API_URL, repo: env.GITHUB_REPOSITORY, token: required('github-token') }),
      server: new Server({
        address: required('server'),
        token: required('token', ' Is the secret set? Workflows started by Dependabot or by forks may not see it.'),
        repo: env.GITHUB_REPOSITORY,
        number: event.number,
      }),
      label,
      allowForks: input('allow-forks') === 'true',
      dir,
      sleep,
      log: console.log,
    })
  } finally {
    await rm(dir, { recursive: true, force: true })
  }
}

try {
  if (!(await main())) process.exitCode = 1
} catch (err) {
  const message = String(err?.message ?? err)
  console.log(`::error::${message.replaceAll('%', '%25').replaceAll('\r', '%0D').replaceAll('\n', '%0A')}`)
  process.exitCode = 1
}
