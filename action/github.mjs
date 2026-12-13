import { createWriteStream } from 'node:fs'
import { Readable } from 'node:stream'
import { pipeline } from 'node:stream/promises'

import { sameName } from './event.mjs'
import { request } from './http.mjs'

// Every comment of the action starts with this, so that it finds its own.
const marker = '<!-- previewd -->'
const author = 'github-actions[bot]'

// GitHub is what the action needs from GitHub, for one repository.
export class GitHub {
  constructor({ api, repo, token }) {
    this.base = `${api}/repos/${repo}`
    this.repo = repo
    this.headers = { authorization: `Bearer ${token}`, accept: 'application/vnd.github+json', 'x-github-api-version': '2022-11-28' }
  }

  async call(method, path, body) {
    const res = await request(this.base + path, {
      method,
      headers: this.headers,
      body: body && JSON.stringify(body),
      ...(method === 'POST' && { patience: 0 }), // it may have arrived
    })
    if (res.ok || res.status === 404) return res
    const { message } = await res.json().catch(() => ({}))
    throw new Error(`GitHub refused ${method} ${path}: HTTP ${res.status} ${message ?? ''}`)
  }

  async pull(number) {
    const res = await this.call('GET', `/pulls/${number}`)
    if (!res.ok) throw new Error(`GitHub does not show pull request ${number}. Does the workflow have the permission "pull-requests: write"?`)
    const pr = await res.json()
    return {
      number,
      open: pr.state === 'open',
      labels: pr.labels.map((l) => l.name),
      sha: pr.head.sha,
      fork: !sameName(pr.head.repo?.full_name, this.repo), // null if the fork was deleted
    }
  }

  // canWrite reports whether user may push to the repository.
  async canWrite(user) {
    const res = await this.call('GET', `/collaborators/${encodeURIComponent(user)}/permission`)
    if (!res.ok) return false
    // GitHub reports the maintain role as write, and triage as read.
    return ['admin', 'write'].includes((await res.json()).permission)
  }

  // withdrawnSince reports whether the label was removed or the pull request
  // closed at time or later.
  async withdrawnSince(number, label, time) {
    for await (const e of this.list(`/issues/${number}/events`)) {
      const withdrawal = e.event === 'closed' || (e.event === 'unlabeled' && sameName(e.label?.name, label))
      if (withdrawal && Date.parse(e.created_at) >= Date.parse(time)) return true
    }
    return false
  }

  // archive saves the sources of a commit to file, as a gzipped tarball.
  async archive(sha, file) {
    const res = await request(`${this.base}/tarball/${sha}`, { headers: this.headers, timeout: 600_000 })
    if (res.status === 404) throw new Error(`GitHub has no commit ${sha} here, or the workflow lacks the permission "contents: read".`)
    if (!res.ok) throw new Error(`GitHub did not send the sources: HTTP ${res.status}`)
    await pipeline(Readable.fromWeb(res.body), createWriteStream(file))
  }

  // comment makes body the action's comment on the pull request. With create
  // false, it only changes an existing one.
  async comment(number, body, { create = true } = {}) {
    body = `${marker}\n${body}`
    const id = await this.findComment(number)
    if (id && (await this.call('PATCH', `/issues/comments/${id}`, { body })).ok) return
    if (!create) return
    const res = await this.call('POST', `/issues/${number}/comments`, { body })
    if (!res.ok) throw new Error(`GitHub does not accept comments on pull request ${number}. Does the workflow have the permission "pull-requests: write"?`)
    // Another run may have done the same just now. The oldest comment stays.
    const { id: own } = await res.json()
    const oldest = await this.findComment(number)
    if (!oldest || oldest === own) return
    await this.call('PATCH', `/issues/comments/${oldest}`, { body })
    await this.call('DELETE', `/issues/comments/${own}`)
  }

  async findComment(number) {
    for await (const c of this.list(`/issues/${number}/comments`)) {
      if (c.user?.login === author && c.body?.startsWith(marker)) return c.id
    }
  }

  async *list(path) {
    for (let page = 1; ; page++) {
      const res = await this.call('GET', `${path}?per_page=100&page=${page}`)
      if (!res.ok) throw new Error(`GitHub does not show ${path}: HTTP ${res.status}`)
      const items = await res.json()
      yield* items
      if (items.length < 100) return
    }
  }
}
