import assert from 'node:assert/strict'
import { test } from 'node:test'

import { converge } from '../converge.mjs'

const [a, b] = ['a'.repeat(40), 'b'.repeat(40)]
const url = 'https://pr-1.example.com'

// world is GitHub and a server in memory. A deployment takes one poll. Set
// onSleep to change something while the action waits.
function world({ allowForks = false, ...pull } = {}) {
  const w = {
    pr: { number: 1, open: true, labels: ['Preview'], sha: a, fork: false, ...pull },
    state: { status: 'none' },
    outcome: (sha) => ({ status: 'ready', sha, url }),
    calls: [],
    comments: [],
    onSleep: () => {},
    onArchive: () => {},
    withdrawnAt: 0,
  }
  const step = async () => {
    const before = w.state
    w.onSleep()
    if (w.state !== before) return
    if (w.state.status === 'deploying') w.state = w.outcome(w.state.sha)
    if (w.state.status === 'deleting') w.state = { status: 'none' }
  }
  w.github = {
    pull: async () => ({ ...w.pr }),
    canWrite: async (user) => user === 'maintainer',
    withdrawnSince: async (_, label, at) => w.withdrawnAt >= at,
    archive: async (sha) => {
      w.calls.push(`archive ${sha[0]}`)
      w.onArchive()
    },
    comment: async (_, body, { create = true } = {}) => {
      if (create || w.comments.length) w.comments.push(body)
    },
  }
  w.server = {
    state: async () => w.state,
    push: async (sha) => {
      w.calls.push(`push ${sha[0]}`)
      w.state = { status: 'deploying', sha }
    },
    remove: async () => {
      w.calls.push('remove')
      return (w.state = { ...w.state, status: 'deleting' })
    },
  }
  w.run = (event = {}) =>
    converge({ number: 1, withdraws: false, ...event }, { ...w, label: 'preview', allowForks, dir: '/tmp', sleep: step, log: () => {} })
  w.last = () => w.comments.at(-1)
  return w
}

const approve = (sha, by = 'maintainer', at = 1) => ({ approval: { sha, by, at } })

test('deploys, updates and deletes', async () => {
  const w = world()
  assert.equal(await w.run(), true)
  assert.deepEqual(w.calls, ['archive a', 'push a'])
  assert.match(w.comments[0], /Deploying a preview of `aaaaaaa`/)
  assert.equal(w.last(), `✅ Preview of \`aaaaaaa\` is ready: ${url}`)

  await w.run() // nothing new
  assert.equal(w.calls.length, 2)

  w.pr.sha = b
  await w.run()
  assert.equal(w.state.sha, b)

  w.pr.open = false
  assert.equal(await w.run({ withdraws: true }), true)
  assert.equal(w.state.status, 'none')
  assert.match(w.last(), /deleted/)
})

test('a pull request without the label stays without a comment', async () => {
  const w = world({ labels: ['bug'] })
  assert.equal(await w.run(), true)
  assert.deepEqual([w.calls, w.comments], [[], []])
})

test('a failure is reported, and another run tries again', async () => {
  const w = world()
  w.outcome = (sha) => ({ status: 'failed', sha, error: 'exit status 1' })
  assert.equal(await w.run(), false)
  assert.match(w.last(), /failed[^]*exit status 1[^]*re-add the `preview` label/)
  assert.equal(w.calls.filter((c) => c === 'push a').length, 1)
  w.outcome = (sha) => ({ status: 'ready', sha, url })
  assert.equal(await w.run(), true)
})

test('follows what happens while it waits', async (t) => {
  await t.test('a new commit', async () => {
    const w = world()
    w.onSleep = () => (w.pr.sha = b)
    await w.run()
    assert.deepEqual([w.state.status, w.state.sha], ['ready', b])
    assert.ok(w.last().includes('bbbbbbb'))
  })
  await t.test('the pull request is closed', async () => {
    const w = world()
    w.onSleep = () => (w.pr.open = false)
    await w.run()
    assert.equal(w.state.status, 'none')
    assert.match(w.last(), /deleted/)
  })
  await t.test('the server forgets the push once', async () => {
    const w = world()
    w.onSleep = () => {
      w.state = { status: 'none' }
      w.onSleep = () => {}
    }
    assert.equal(await w.run(), true)
    assert.equal(w.state.status, 'ready')
  })
  await t.test('the server forgets every push', async () => {
    const w = world()
    w.onSleep = () => (w.state = { status: 'none' })
    await assert.rejects(w.run(), /did not start/)
    assert.match(w.last(), /failed[^]*did not start/)
  })
})

test('a label that comes back stops the deletion', async () => {
  const w = world()
  await w.run()
  w.pr.labels = []
  w.onSleep = () => { // another run pushes again
    w.pr.labels = ['preview']
    w.state = { status: 'deploying', sha: a }
    w.onSleep = () => {}
  }
  assert.equal(await w.run({ withdraws: true }), true)
  assert.equal(w.state.status, 'ready')
  assert.equal(w.calls.filter((c) => c === 'remove').length, 1)
  assert.match(w.last(), /is ready/)
})

test('looks again after downloading', async () => {
  const w = world()
  w.onArchive = () => {
    w.pr.sha = b
    w.onArchive = () => {}
    throw new Error('no commit') // gone after a force push
  }
  assert.equal(await w.run(), true)
  assert.deepEqual(w.calls, ['archive a', 'archive b', 'push b'])
  assert.ok(w.comments.every((c) => !c.includes('failed')))
})

test('an error while pushing is reported', async () => {
  const w = world()
  w.server.push = async () => { throw new Error('too large') }
  await assert.rejects(w.run(), /too large/)
  assert.match(w.last(), /failed[^]*too large/)
})

test('forks are not deployed by default', async () => {
  const w = world({ fork: true })
  await w.run()
  await w.run(approve(a))
  assert.deepEqual(w.calls, [])
  assert.match(w.last(), /disabled for pull requests from forks/)
})

test('forks deploy approved commits only', async () => {
  const w = world({ fork: true, allowForks: true })
  await w.run()
  assert.match(w.last(), new RegExp(`need a maintainer's approval[^]*/preview ${a}`))
  await w.run(approve(a, 'mallory'))
  assert.deepEqual(w.calls, [])

  await w.run(approve(a))
  assert.equal(w.state.sha, a)
  assert.doesNotMatch(w.last(), /not approved/)

  w.pr.sha = b // pushed after the approval
  await w.run()
  assert.equal(w.state.sha, a)
  assert.match(w.last(), new RegExp(`aaaaaaa\` is ready[^]*/preview ${b}`))

  await w.run(approve(b))
  assert.equal(w.state.sha, b)
})

test('withdrawing an approval holds even if the label is back', async () => {
  const w = world({ fork: true, allowForks: true })
  await w.run(approve(a))
  await w.run({ withdraws: true })
  assert.equal(w.state.status, 'none')
  assert.match(w.last(), /need a maintainer's approval/)

  w.onSleep = () => { // while the approved commit is deployed
    w.state = { status: 'none' }
    w.onSleep = () => {}
  }
  await w.run(approve(a))
  assert.equal(w.state.status, 'none')
})

test('a withdrawn approval is not used', async (t) => {
  const late = async (change) => {
    const w = world({ fork: true, allowForks: true })
    change(w)
    await w.run(approve(a))
    assert.equal(w.state.status, 'none')
    assert.match(w.last(), /need a maintainer's approval/)
    return w.calls
  }
  await t.test('before the run starts', async () => {
    assert.deepEqual(await late((w) => (w.withdrawnAt = 1)), [])
  })
  await t.test('while downloading', async () => {
    assert.deepEqual(await late((w) => (w.onArchive = () => (w.withdrawnAt = 2))), ['archive a'])
  })
  await t.test('nor held against a newer one', async () => {
    const w = world({ fork: true, allowForks: true })
    w.withdrawnAt = 1
    await w.run(approve(a, 'maintainer', 2))
    await w.run(approve(a, 'maintainer', 1)) // starts late
    assert.deepEqual([w.state.status, w.calls], ['ready', ['archive a', 'push a']])
  })
  await t.test('nor held against a commit approved meanwhile', async () => {
    const w = world({ fork: true, allowForks: true })
    w.onSleep = () => {
      w.withdrawnAt = 2
      w.state = { status: 'ready', sha: b, url }
      w.onSleep = () => {}
    }
    await w.run(approve(a))
    assert.deepEqual([w.state, w.calls], [{ status: 'ready', sha: b, url }, ['archive a', 'push a']])
  })
  await t.test('while the push is on its way', async () => {
    const calls = await late((w) => (w.onSleep = () => (w.withdrawnAt = 2)))
    assert.deepEqual(calls, ['archive a', 'push a', 'remove'])
  })
})

test('the comment offers a commit that came while deploying', async () => {
  const w = world({ fork: true, allowForks: true })
  w.onSleep = () => (w.pr.sha = b)
  await w.run(approve(a))
  assert.match(w.last(), new RegExp(`aaaaaaa\` is ready[^]*/preview ${b}`))
})

test('a failed fork is retried by an approval only', async () => {
  const w = world({ fork: true, allowForks: true })
  w.outcome = (sha) => ({ status: 'failed', sha, error: 'x' })
  assert.equal(await w.run(approve(a)), false)
  assert.ok(w.last().includes(`commenting \`/preview ${a}\``))
  await w.run()
  assert.equal(w.calls.filter((c) => c === 'push a').length, 1)
  await w.run(approve(a))
  assert.equal(w.calls.filter((c) => c === 'push a').length, 2)
})

test('two approvals at once do not fight', async () => {
  const w = world({ fork: true, allowForks: true })
  w.onSleep = () => {
    w.state = { status: 'deploying', sha: b } // by the other run
    w.onSleep = () => {}
  }
  await w.run(approve(a))
  assert.deepEqual([w.state.sha, w.calls], [b, ['archive a', 'push a']])
  assert.ok(w.last().includes('bbbbbbb'))
})
