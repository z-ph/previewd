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
  const wanted = (pr) => pr.open && pr.labels.some((l) => sameName(l, label))
  const superseded = (pr, sha) => !wanted(pr) || (!pr.fork && pr.sha !== sha)

  let approved // a commit of a fork that this run may push
  if (event.approval) {
    const { sha, by } = event.approval
    if (!allowForks || !(await github.canWrite(by))) {
      log(`Ignoring the approval: ${allowForks ? `${by} has no write access` : '"allow-forks" is not true'}.`)
      return true
    }
    approved = sha
  }
  // An approval ends when the label is removed or the pull request is closed,
  // even if the label is back by now: it takes less access to add a label than
  // to approve.
  const withdrawn = async () => Boolean(event.approval) && (await github.withdrawnSince(number, label, event.approval.at))
  let unconfirmed = false // pushed a commit of a fork, withdrawal not checked since
  let revoke = event.withdraws && (await github.pull(number)).fork

  const pushes = new Map()
  for (;;) {
    const pr = await github.pull(number)
    const state = await server.state()
    const unwanted = !wanted(pr) || (pr.fork && !allowForks)
    if (unwanted || revoke) {
      if (state.status !== 'none') {
        let now = state.status === 'deleting' ? state : await server.remove()
        while (now.status === 'deleting') {
          await wait()
          now = await server.state()
        }
        continue // look again: the label may be back
      }
      revoke = false
      if (!unwanted) continue
      if (wanted(pr)) await github.comment(number, text.forksDisabled)
      else await github.comment(number, text.deleted, { create: false })
      log('The pull request has no preview.')
      return true
    }
    if (approved && (await withdrawn())) approved = undefined
    // Without a new approval, a fork keeps the commit that was pushed before.
    const sha = pr.fork ? approved ?? state.sha : pr.sha
    if (!sha) {
      await github.comment(number, text.notApproved + text.approvalHint(pr.sha))
      return true
    }
    const hint = (now) => (now.fork && sha !== now.sha ? text.approvalHint(now.sha) : '')

    const count = pushes.get(sha) ?? 0
    const mayPush = !pr.fork || approved
    const retry = state.status === 'failed' && count === 0
    if (mayPush && (state.sha !== sha || state.status === 'deleting' || retry)) {
      try {
        if (count === maxPushes) throw new Error('The server did not start the deployment. Its log has the details.')
        await github.comment(number, text.deploying(sha) + hint(pr))
        pushes.set(sha, count + 1)
        const file = join(dir, `${sha}.tar.gz`)
        await github.archive(sha, file)
        // Downloading takes a while. Do not run what is not wanted any more.
        if (superseded(await github.pull(number), sha) || (pr.fork && (await withdrawn()))) continue
        log(`Pushing ${sha}`)
        unconfirmed = pr.fork
        await server.push(sha, file, { once: pr.fork })
        approved = undefined // used up
      } catch (err) {
        const now = await github.pull(number)
        if (superseded(now, sha)) continue // the commit may be gone for that reason
        const body = text.failed({ sha, error: err.message }, { fork: pr.fork, label }) + hint(now)
        await github.comment(number, body).catch(() => {}) // err matters more
        throw err
      }
    }
    let now = await server.state()
    while (now.sha === sha && now.status === 'deploying') {
      await wait()
      now = await server.state()
    }
    if (now.sha !== sha || !['ready', 'failed'].includes(now.status)) {
      unconfirmed = false
      await wait()
      continue // another run changed it, or the server lost the push
    }
    const after = await github.pull(number)
    if (superseded(after, sha)) continue
    if (unconfirmed) {
      unconfirmed = false
      revoke = await withdrawn() // while the push was on its way
      if (revoke) continue
    }

    const ok = now.status === 'ready'
    await github.comment(number, (ok ? text.ready(now) : text.failed(now, { fork: after.fork, label })) + hint(after))
    log(ok ? `The preview is ready: ${now.url}` : 'The preview failed. The comment on the pull request has the details.')
    return ok
  }
}
