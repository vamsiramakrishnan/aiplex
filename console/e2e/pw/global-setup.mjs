// Starts the seeded local stack (e2e/run.sh) for the Playwright projects
// unless AIPLEX_E2E_HARNESS already names a running one, and stops it after.
// API_PORT and CONSOLE_PORT choose its ports (run.sh defaults: 18080, 19090).
import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'

const runSh = new URL('../run.sh', import.meta.url).pathname

export default async function globalSetup() {
  if (process.env.AIPLEX_E2E_HARNESS) return undefined
  const work = fs.mkdtempSync(path.join(os.tmpdir(), 'aiplex-pw-'))
  const printed = execFileSync(runSh, ['start', work], { env: { QUOTA_TARIFF: '1', ...process.env }, encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'] })
  process.env.AIPLEX_E2E_HARNESS = printed.trim().split('\n').pop()
  process.env.AIPLEX_E2E_CONSOLE ??= `http://127.0.0.1:${process.env.CONSOLE_PORT ?? 19090}`
  return () => {
    execFileSync(runSh, ['stop', work], { stdio: 'inherit' })
    fs.rmSync(work, { recursive: true, force: true })
  }
}
