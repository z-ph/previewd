import { join } from 'node:path'

import * as text from './comment.mjs'
import { sameName } from './event.mjs'

const poll = 3_000
const patience = 60 * 60_000
const maxPushes = 3 // of one commit, if the server loses them

// converge brings the preview in line with the pull request as it is now, not
// as it was when the event happened, and reports the outcome in the comment.
// It looks again after every step. Runs for several events of one pull request
// may therefore overlap: the one that finishes last has seen the newest state.
//
// It returns false if the preview failed.
export async function converge(event, { github, server, label, allowForks, dir, sleep, log }) {
  const { number } = event
  const end = Date.now() + patience
  const wait = async () => {
    if (Date.now() > end) throw new Error('The server did not finish within an hour.')
    await sleep(poll)
  }
  const remove = async () => {
    let state = await server.state()
    while (state.status !== 'none') {
      if (state.status !== 'deleting') state = await server.remove()
      if (state.status === 'none') break
      await wait()
      state = await server.state()
    }
  }
  const wanted = (pr) => pr.open && pr.labels.some((l) => sameName(l, label))

  let approved // a commit of a fork that this run may push
  if (event.approval) {
    const { sha, by } = event.approval
    if (!allowForks || !(await github.canWrite(by))) {
      log(`Ignoring the approval: ${allowForks ? `${by} has no write access` : '"allow-forks" is not true'}.`)
      return true
    }
    approved = sha
  }
  if (event.withdraws && (await github.pull(number)).fork) {
    // Even if the label is back by now: it takes less access to add a label
    // than to approve.
    await remove()
  }

  const pushes = new Map()
  for (;;) {
    const pr = await github.pull(number)
    if (!wanted(pr)) {
      await remove()
      await github.comment(number, text.deleted, { create: false })
      log('The pull request has no preview.')
      return true
    }
    if (pr.fork && !allowForks) {
      await remove()
      await github.comment(number, text.forksDisabled)
      return true
    }
    const state = await server.state()
    // Without a new approval, a fork keeps the commit that was pushed before.
    const sha = pr.fork ? approved ?? state.sha : pr.sha
    if (!sha) {
      await github.comment(number, text.notApproved + text.approvalHint(pr.sha))
      return true
    }
    const hint = pr.fork && sha !== pr.sha ? text.approvalHint(pr.sha) : ''

    const count = pushes.get(sha) ?? 0
    const mayPush = !pr.fork || approved
    const retry = state.status === 'failed' && count === 0
    if (mayPush && (state.sha !== sha || state.status === 'deleting' || retry)) {
      try {
        if (count === maxPushes) throw new Error('The server did not start the deployment. Its log has the details.')
        pushes.set(sha, count + 1)
        await github.comment(number, text.deploying(sha) + hint)
        const file = join(dir, `${sha}.tar.gz`)
        await github.archive(sha, file)
        log(`Pushing ${sha}`)
        await server.push(sha, file)
        approved = undefined // used up: it must not outlive a withdrawal
      } catch (err) {
        await github.comment(number, text.failed({ sha, error: err.message }, { fork: pr.fork, label }) + hint)
        throw err
      }
    }
    let now = await server.state()
    while (now.sha === sha && now.status === 'deploying') {
      await wait()
      now = await server.state()
    }
    if (now.sha !== sha || !['ready', 'failed'].includes(now.status)) {
      await wait()
      continue // another run changed it, or the server lost the push
    }
    const after = await github.pull(number)
    if (!wanted(after) || (!after.fork && after.sha !== sha)) continue

    const ok = now.status === 'ready'
    await github.comment(number, (ok ? text.ready(now) : text.failed(now, { fork: pr.fork, label })) + hint)
    log(ok ? `The preview is ready: ${now.url}` : 'The preview failed. The comment on the pull request has the details.')
    return ok
  }
}
