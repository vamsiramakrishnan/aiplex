// Fixtures for the Playwright projects. Sessions come from lib.mjs, so they
// sign in the same way as the scripted checks and record the event-flow edges
// they exercise (AIPLEX_E2E_EDGES_DIR, see graph.mjs).
import { test as base, expect } from '@playwright/test'
import { loadHarness, newSession, unexpectedProblems } from '../lib.mjs'
import { axeScan, describeViolation, loadAxeBaseline } from '../axe.mjs'

export { expect }
export const consoleURL = new URL(process.env.AIPLEX_E2E_CONSOLE ?? 'http://127.0.0.1:19090').origin
const axeBaseline = loadAxeBaseline()

export const test = base.extend({
  harness: [async ({}, provide) => {
    if (!process.env.AIPLEX_E2E_HARNESS) throw Error('AIPLEX_E2E_HARNESS is not set; global-setup.mjs starts the stack')
    await provide(loadHarness(process.env.AIPLEX_E2E_HARNESS))
  }, { scope: 'worker' }],
  // signIn('admin' | 'deployer' | 'norole' | 'anonymous', { width, height, dark }) -> { page, context, problems }
  signIn: async ({ browser, harness }, provide, testInfo) => {
    const sessions = []
    await provide(async (role, opts = {}) => {
      const token = role === 'anonymous' ? null : harness[role + '_token']
      if (token === undefined) throw Error('Unknown role ' + role)
      const s = await newSession(browser, consoleURL, token, { source: 'pw-' + testInfo.project.name, ...opts })
      s.page.setDefaultTimeout(10_000)
      sessions.push(s)
      return s
    })
    for (const s of sessions) await s.context.close()
  },
})

/** Waits for the screen's heading: lazy routes show it once their chunk has loaded. */
export async function screen(page, heading) {
  await expect(page.locator('main h1:visible').first()).toHaveText(heading)
  await page.evaluate(() => document.fonts.ready.then(() => true))
}

/** No serious or critical axe violation outside the baseline (e2e/baselines/axe.json). */
export async function expectAccessible(page, name) {
  const failing = (await axeScan(page, name, axeBaseline)).filter((v) => !v.allowed)
  expect(failing.map(describeViolation), 'axe violations on ' + name).toEqual([])
}

/** No console error, page error, failed request or HTTP error the scripted checks would not allow. */
export async function expectNoProblems(session) {
  const problems = await unexpectedProblems(session)
  expect(problems.map((p) => p.text), 'browser and HTTP problems').toEqual([])
  session.problems.length = 0
}
