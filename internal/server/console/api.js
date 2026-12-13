// The API of previewd, and the token for it.

const KEY = 'previewd-token'

export const token = {
  get: () => localStorage.getItem(KEY),
  set: value => localStorage.setItem(KEY, value),
  clear: () => localStorage.removeItem(KEY),
}

export class WrongToken extends Error {}

async function call(path, options = {}) {
  const secret = token.get() ?? ''
  // Browsers refuse to send other characters, with an obscure error.
  if (!/^[\x21-\x7e]+$/.test(secret)) throw new WrongToken()
  const res = await fetch('/api/' + path, { ...options, cache: 'no-store', headers: { Authorization: 'Bearer ' + secret } })
  if (res.status === 401) throw new WrongToken()
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText)
  return res
}

const previewPath = p => `previews/${p.repo}/${p.number}`
const servicePath = (p, service) => `${previewPath(p)}/services/${encodeURIComponent(service)}`

export const overview = async () => (await call('overview')).json()
export const remove = p => call(previewPath(p), { method: 'DELETE' })
export const usage = async (p, service, signal) => (await call(servicePath(p, service) + '/usage', { signal })).json()

// logs calls write for every piece of the log. While the service runs, it goes on
// until signal aborts.
export async function logs(p, service, signal, write) {
  const res = await call(servicePath(p, service) + '/logs', { signal })
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader()
  for (;;) {
    const { done, value } = await reader.read()
    if (done) return
    write(value)
  }
}
