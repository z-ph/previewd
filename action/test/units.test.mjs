import assert from 'node:assert/strict'
import { mkdtemp, readFile, writeFile } from 'node:fs/promises'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

import { codeBlock } from '../comment.mjs'
import { parseEvent } from '../event.mjs'
import { GitHub } from '../github.mjs'
import { Server } from '../server.mjs'

const sha = 'a1'.repeat(20)

test('parseEvent', () => {
  const pr = (action, label, { name = 'pull_request', from = 'Acme/App' } = {}) =>
    parseEvent(name, {
      action, number: 7, label: label && { name: label },
      pull_request: { head: { repo: from && { full_name: from } } }, repository: { full_name: 'acme/app' },
    }, 'preview')
  assert.deepEqual(pr('synchronize'), { number: 7, withdraws: false })
  assert.deepEqual(pr('labeled', 'Preview'), { number: 7, withdraws: false })
  assert.deepEqual(pr('unlabeled', 'preview'), { number: 7, withdraws: true })
  assert.deepEqual(pr('closed'), { number: 7, withdraws: true })
  assert.equal(pr('unlabeled', 'bug'), null)
  for (const from of ['mallory/app', null]) {
    assert.equal(pr('synchronize', undefined, { from }), null)
    assert.deepEqual(pr('synchronize', undefined, { from, name: 'pull_request_target' }), { number: 7, withdraws: false })
  }

  const comment = (body, { action = 'created', type = 'User', pull_request = {} } = {}) =>
    parseEvent('issue_comment', { action, issue: { number: 7, pull_request }, comment: { body, user: { login: 'alice', type }, created_at: 'now' } }, 'preview')
  const approval = { number: 7, withdraws: false, approval: { sha, by: 'alice', at: 'now' } }
  assert.deepEqual(comment(`/preview ${sha}`), approval)
  assert.deepEqual(comment(` /preview \t${sha.toUpperCase()}\r\n`), approval)
  for (const body of ['/preview', `/preview ${sha.slice(1)}`, `/preview ${sha}a`, `/preview ${sha}\nthanks`, `> /preview ${sha}`, `/previews ${sha}`]) {
    assert.equal(comment(body), null, body)
  }
  assert.equal(comment(`/preview ${sha}`, { action: 'edited' }), null)
  assert.equal(comment(`/preview ${sha}`, { type: 'Bot' }), null)
  assert.equal(comment(`/preview ${sha}`, { pull_request: null }), null)
  assert.throws(() => parseEvent('push', {}, 'preview'), /push/)
})

test('codeBlock', () => {
  assert.equal(codeBlock(' \x1b[31mred\x1b[0m\r\x07\n'), '```text\nred\n```')
  assert.equal(codeBlock('a ``` @b ````'), '`````text\na ``` @b ````\n`````')
  const long = codeBlock('x'.repeat(5000) + 'end')
  assert.ok(long.length < 4200 && long.includes('…x') && long.includes('end\n'))
  assert.equal(codeBlock(undefined), '```text\n\n```')
})

// listen serves requests with handle(req, body) => [status, body, headers] and
// returns the address and the requests seen.
async function listen(t, handle) {
  const seen = []
  const srv = createServer(async (req, res) => {
    const chunks = await Array.fromAsync(req)
    const body = Buffer.concat(chunks).toString()
    seen.push({ method: req.method, url: req.url, headers: req.headers, body })
    const [status, reply = '', headers = {}] = handle(req, body)
    res.writeHead(status, headers).end(typeof reply === 'string' ? reply : JSON.stringify(reply))
  })
  await new Promise((resolve) => srv.listen(0, '127.0.0.1', resolve))
  t.after(() => srv.close())
  return { address: `http://127.0.0.1:${srv.address().port}`, seen }
}

test('Server', async (t) => {
  let reply = [202, { status: 'deploying', sha }]
  const { address, seen } = await listen(t, () => reply)
  const s = new Server({ address: address + '/', token: 'secret', repo: 'acme/app', number: 7 })
  const file = join(await mkdtemp(join(tmpdir(), 'previewd-test-')), 'f')
  await writeFile(file, 'sources')
  assert.deepEqual(await s.push(sha, file), { status: 'deploying', sha })
  const [{ method, url, headers, body }] = seen
  assert.deepEqual([method, url, body], ['PUT', `/api/previews/acme/app/7?sha=${sha}`, 'sources'])
  assert.deepEqual([headers.authorization, headers['content-length']], ['Bearer secret', '7'])

  for (const [answer, message] of [
    [[401, 'previewd: wrong token'], /not the PREVIEWD_TOKEN/],
    [[401, 'login'], /no previewd at the address/],
    [[413], /too large/],
    [[500, 'internal error'], /HTTP 500: internal error/],
    [[404, 'x'], /no previewd/],
    [[200, '<html>'], /no previewd/],
    [[302, '', { location: '/' }], /no previewd/],
  ]) {
    reply = answer
    await assert.rejects(s.state(), message)
  }
})

test('Server.push tries once if told so', async (t) => {
  const { address, seen } = await listen(t, () => [504])
  const s = new Server({ address, token: 't', repo: 'acme/app', number: 7 })
  const file = join(await mkdtemp(join(tmpdir(), 'previewd-test-')), 'f')
  await writeFile(file, 'sources')
  await assert.rejects(s.push(sha, file, { once: true }), /504/)
  assert.equal(seen.length, 1)
})

test('Server refuses to send the token in the clear', () => {
  const make = (address) => new Server({ address, token: 't', repo: 'a/b', number: 1 })
  for (const address of ['http://example.com', 'example.com', 'ftp://example.com']) assert.throws(() => make(address), /"server" must/)
  make('http://localhost:8080')
  make('https://example.com')
})

test('GitHub', async (t) => {
  const own = { id: 5, user: { login: 'github-actions[bot]' }, body: '<!-- previewd -->\nold' }
  const forged = { id: 4, user: { login: 'mallory' }, body: '<!-- previewd -->\nold' }
  let comments = [...Array(100).fill(forged), own]
  let meanwhile = [] // written by another run at the same time
  const { address, seen } = await listen(t, (req) => {
    const route = `${req.method} ${req.url.replace('/repos/acme/app', '')}`
    const page = Number(/&page=(\d+)/.exec(req.url)?.[1]) - 1
    if (route.startsWith('GET /issues/7/comments')) return [200, comments.slice(page * 100, page * 100 + 100)]
    if (route === 'POST /issues/7/comments') {
      comments = [...comments, ...meanwhile, { ...own, id: 6 }]
      return [201, { id: 6 }]
    }
    return {
      'GET /pulls/7': [200, { state: 'open', labels: [{ name: 'x' }], head: { sha, repo: { full_name: 'Acme/App' } } }],
      'GET /pulls/8': [200, { state: 'closed', labels: [], head: { sha, repo: null } }],
      'GET /collaborators/alice/permission': [200, { permission: 'write' }],
      'GET /collaborators/bob/permission': [200, { permission: 'read' }],
      [`GET /tarball/${sha}`]: [302, '', { location: '/codeload' }],
      'GET /codeload': [200, 'tarball'],
      'GET /issues/7/events?per_page=100&page=1': [200, [
        { event: 'closed', created_at: '2026-01-01T00:00:00Z' },
        { event: 'unlabeled', label: { name: 'Preview' }, created_at: '2026-01-02T00:00:00Z' },
        { event: 'unlabeled', label: { name: 'bug' }, created_at: '2026-01-04T00:00:00Z' },
      ]],
      'PATCH /issues/comments/5': [200, {}],
      'DELETE /issues/comments/6': [204],
      'GET /pulls/9': [403, { message: 'no access' }],
    }[route] ?? [404, {}]
  })
  const gh = new GitHub({ api: address, repo: 'acme/app', token: 't' })
  assert.deepEqual(await gh.pull(7), { number: 7, open: true, labels: ['x'], sha, fork: false })
  assert.deepEqual(await gh.pull(8), { number: 8, open: false, labels: [], sha, fork: true })
  await assert.rejects(gh.pull(9), /no access/)
  assert.deepEqual([await gh.canWrite('alice'), await gh.canWrite('bob'), await gh.canWrite('eve')], [true, false, false])

  for (const [time, want] of [['2026-01-01T00:00:00Z', true], ['2026-01-02T00:00:00Z', true], ['2026-01-03T00:00:00Z', false]]) {
    assert.equal(await gh.withdrawnSince(7, 'preview', time), want, time)
  }

  const file = join(await mkdtemp(join(tmpdir(), 'previewd-test-')), 'f')
  await gh.archive(sha, file)
  assert.equal(await readFile(file, 'utf8'), 'tarball')
  await assert.rejects(gh.archive('b'.repeat(40), file), /no commit/)

  const writes = () => seen.filter((r) => r.method !== 'GET').map((r) => `${r.method} ${r.body && JSON.parse(r.body).body}`.trim())
  await gh.comment(7, 'one')
  comments = [forged]
  await gh.comment(7, 'two', { create: false })
  await gh.comment(7, 'three')
  assert.deepEqual(writes(), ['PATCH <!-- previewd -->\none', 'POST <!-- previewd -->\nthree'])

  comments = []
  meanwhile = [own]
  seen.length = 0
  await gh.comment(7, 'four')
  assert.deepEqual(writes(), ['POST <!-- previewd -->\nfour', 'PATCH <!-- previewd -->\nfour', 'DELETE'])
})
