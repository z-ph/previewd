import { openAsBlob } from 'node:fs'

import { request } from './http.mjs'

const local = ['localhost', '127.0.0.1', '[::1]']

// Server is the API of previewd for one pull request. A state is
// {status, sha, url, error}. The status is "none" without a preview, else
// "deploying", "ready", "failed" or "deleting".
export class Server {
  constructor({ address, token, repo, number }) {
    const url = URL.parse(address)
    if (!url || !['https:', 'http:'].includes(url.protocol)) {
      throw new Error('The input "server" must be an address such as https://previewd.preview.example.com')
    }
    if (url.protocol === 'http:' && !local.includes(url.hostname)) {
      throw new Error('The input "server" must start with https://, or anybody on the way can read the token.')
    }
    this.url = `${url.origin}${url.pathname.replace(/\/+$/, '')}/api/previews/${repo}/${number}`
    this.headers = { authorization: `Bearer ${token}` }
  }

  state() {
    return this.call('GET')
  }

  // remove asks for the deletion of the preview.
  remove() {
    return this.call('DELETE')
  }

  // push asks for a deployment of the sources in file, as commit sha. With
  // once, it does not try again: the first attempt may have arrived, and been
  // followed by a deletion.
  async push(sha, file, { once = false } = {}) {
    const body = await openAsBlob(file)
    return this.call('PUT', `?sha=${sha}`, { body, timeout: 900_000, ...(once && { patience: 0 }) })
  }

  async call(method, query = '', options = {}) {
    // A redirect would turn PUT into GET, or send the token elsewhere.
    const res = await request(this.url + query, { method, headers: this.headers, redirect: 'manual', ...options })
    const text = await res.text()
    if (res.ok) {
      const state = parse(text)
      if (typeof state?.status === 'string') return state
    }
    throw new Error(explain(res, text))
  }
}

function parse(text) {
  try {
    return JSON.parse(text)
  } catch {
    return null
  }
}

function explain(res, text) {
  if (res.status === 401 && text.startsWith('previewd')) return 'The token is not the PREVIEWD_TOKEN of the server.'
  if (res.status === 413) {
    return 'The sources are too large for the server, or for the reverse proxy in front of it (nginx: client_max_body_size).'
  }
  if ([400, 500].includes(res.status)) return `The server answered HTTP ${res.status}: ${text.slice(0, 200).trim()}`
  return `There is no previewd at the address in "server": it answered HTTP ${res.status}.`
}
