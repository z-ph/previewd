// request is fetch for calls that may be repeated: while the other side does
// not answer properly, it tries again for up to patience milliseconds.
export async function request(url, { timeout = 30_000, patience = 120_000, pause = 3_000, ...options }) {
  const end = Date.now() + patience
  for (;;) {
    let failure
    try {
      const res = await fetch(url, { ...options, signal: AbortSignal.timeout(timeout) })
      if (![502, 503, 504].includes(res.status)) return res
      failure = `HTTP ${res.status}`
      await res.body?.cancel()
    } catch (err) {
      failure = err.cause?.code ?? err.cause?.message ?? err.message
    }
    // The address may carry a credential after a redirect: name the host only.
    if (Date.now() + pause > end) throw new Error(`${new URL(url).host} does not answer: ${failure}`)
    await new Promise((resolve) => setTimeout(resolve, pause))
  }
}
