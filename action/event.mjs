// The command must be the whole comment, and the commit id must be complete:
// for a short one, the author of a fork can make a second commit that also
// matches.
const approval = /^\/preview[ \t]+([0-9a-f]{40})$/i

export const sameName = (a, b) => (a ?? '').toLowerCase() === (b ?? '').toLowerCase()

// parseEvent reduces the event that started the workflow to what matters, or
// to null if it does not concern the preview:
//   number     the pull request
//   withdraws  true if it takes back the approval of a fork's commit
//   approval   {sha, by, at}, not checked yet whether that account may approve
export function parseEvent(name, payload, label) {
  switch (name) {
    case 'pull_request':
    case 'pull_request_target': {
      const { action, number, pull_request, repository } = payload
      // GitHub withholds the token of the server from such a run.
      if (name === 'pull_request' && !sameName(pull_request.head.repo?.full_name, repository.full_name)) return null
      if (['labeled', 'unlabeled'].includes(action) && !sameName(payload.label?.name, label)) return null
      return { number, withdraws: ['closed', 'unlabeled'].includes(action) }
    }
    case 'issue_comment': {
      const { action, issue, comment } = payload
      const command = approval.exec(comment.body.trim())
      if (action !== 'created' || !issue.pull_request || !command || comment.user.type !== 'User') return null
      return { number: issue.number, withdraws: false, approval: { sha: command[1].toLowerCase(), by: comment.user.login, at: comment.created_at } }
    }
  }
  throw new Error(`previewd does not work with the event ${name}. Use pull_request, pull_request_target or issue_comment.`)
}
