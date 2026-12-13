import { stripVTControlCharacters } from 'node:util'

const maxErrorText = 4096

const short = (sha) => sha.slice(0, 7)

export const deploying = (sha) => `⏳ Deploying a preview of \`${short(sha)}\`…`

export const deleted = '🗑️ Preview deleted.'

export const ready = ({ sha, url }) => `✅ Preview of \`${short(sha)}\` is ready: ${url}`

export const forksDisabled = '⏸️ Not deployed: previews are disabled for pull requests from forks.'

export const notApproved = '⏸️ Not deployed: commits from forks need a maintainer\'s approval.'

// failed tells what went wrong with sha and how to try again.
export function failed({ sha, error }, { fork, label }) {
  const next = fork
    ? `Somebody with write access can try this commit again by commenting \`/preview ${sha}\`. A fix is a new commit and needs its own approval.`
    : `Push a fix, or remove and re-add the \`${label}\` label to try this commit again.`
  return `❌ Preview of \`${short(sha)}\` failed.\n\n${codeBlock(error)}\n\n${next}`
}

// approvalHint says how to approve the newest commit of a fork.
export const approvalHint = (sha) =>
  `\n\nThe newest commit of this fork, \`${short(sha)}\`, is not approved. If you have write access and reviewed that commit, ` +
  `run it by commenting:\n\n\`\`\`text\n/preview ${sha}\n\`\`\``

// codeBlock renders untrusted text (build output, compose errors) so that
// nothing in it is interpreted as Markdown or as a mention. It keeps the end,
// where the cause of a failure is.
export function codeBlock(text) {
  text = stripVTControlCharacters(text ?? '').replace(/[^\P{Cc}\n\t]/gu, '').trim()
  if (text.length > maxErrorText) text = '…' + text.slice(-maxErrorText).toWellFormed()
  let fence = '```'
  while (text.includes(fence)) fence += '`'
  return `${fence}text\n${text}\n${fence}`
}
