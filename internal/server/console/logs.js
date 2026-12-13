import { logs } from './api.js'
import { el } from './dom.js'

const MAX_TEXT = 400_000 // characters kept
const RETRY = 5000

// Colours and other terminal codes.
const codes = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-_])/g

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))

// logView shows the log of a service until signal aborts. current returns the
// service as it is now.
export function logView(preview, current, signal) {
  const service = current().name
  const text = document.createTextNode('')
  const out = el('pre', { tabindex: 0, 'aria-label': 'Logs' }, text)
  const state = el('small', {}, 'connecting')

  const append = piece => {
    const atEnd = out.scrollHeight - out.scrollTop - out.clientHeight < 30
    text.appendData(piece.replace(codes, ''))
    if (text.length > MAX_TEXT) text.deleteData(0, text.length - MAX_TEXT)
    if (atEnd) out.scrollTop = out.scrollHeight
  }

  const startedAt = () => current()?.startedAt
  const running = () => current()?.state === 'running'

  async function follow() {
    while (!signal.aborted) {
      const before = startedAt()
      try {
        const log = await logs(preview, service, signal)
        state.textContent = running() ? 'last 200 lines, live' : 'last 200 lines'
        const { done, value } = await log.read()
        if (done) state.textContent = 'no output'
        else {
          text.data = '' // the last lines come again
          append(value)
          for (let next; !(next = await log.read()).done;) append(next.value)
        }
      } catch {
        state.textContent = 'not available'
      }
      // Proxies end quiet connections. The log of a container that stopped is
      // complete, unless it starts again.
      do await sleep(RETRY); while (!signal.aborted && !running() && startedAt() === before)
    }
  }
  follow()
  return el('section', {}, el('div', { class: 'title' }, el('h3', {}, 'Logs'), state), out)
}
