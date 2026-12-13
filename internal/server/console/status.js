// What states mean to people. level is ok, wait, bad or off.

const previewLevels = { ready: 'ok', deploying: 'wait', deleting: 'wait', failed: 'bad' }

export const previewStatus = p => ({ level: previewLevels[p.status] ?? 'off', text: p.status })

export function serviceStatus(p, s) {
  switch (s.state) {
    case '':
    case 'created':
      return p.status === 'deploying' ? { level: 'wait', text: 'waiting' } : { level: 'off', text: 'not started' }
    case 'running':
      if (s.health === 'unhealthy') return { level: 'bad', text: 'unhealthy' }
      if (s.health === 'starting') return { level: 'wait', text: 'starting' }
      return { level: 'ok', text: s.health === 'healthy' ? 'healthy' : 'running' }
    case 'exited':
      if (s.done) return { level: 'off', text: 'finished' }
      return { level: 'bad', text: `exited with ${s.exitCode ?? 0}` }
    default:
      return { level: 'bad', text: s.state }
  }
}

export const hasProblem = p => p.status === 'failed' || p.services.some(s => serviceStatus(p, s).level === 'bad')

export const matches = (p, query) =>
  [`${p.repo} #${p.number}`, ...p.services.map(s => s.name)].join(' ').toLowerCase().includes(query.trim().toLowerCase())

const units = [[86400, 'day'], [3600, 'hour'], [60, 'minute']]

export function duration(ms) {
  const seconds = Math.max(0, ms / 1000)
  for (const [size, name] of units) {
    const n = Math.floor(seconds / size)
    if (n) return `${n} ${name}${n > 1 ? 's' : ''}`
  }
  return 'less than a minute'
}

export const since = time => duration(Date.now() - Date.parse(time))
export const until = time => duration(Date.parse(time) - Date.now())
export const gigabytes = bytes => `${(bytes / 1e9).toFixed(bytes < 1e10 ? 1 : 0)} GB`
