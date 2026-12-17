// Playwright projects for the Console. The stack comes from e2e/run.sh
// (started by e2e/pw/global-setup.mjs unless AIPLEX_E2E_HARNESS names a
// running one). See console/README.md, "Browser checks".
//   npx playwright test --project smoke     # PR smoke: critical journeys + axe
//   e2e/visual.sh                            # visual baselines, in the pinned Linux container
import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: 'e2e/pw',
  globalSetup: './e2e/pw/global-setup.mjs',
  forbidOnly: Boolean(process.env.CI),
  retries: 0,
  workers: process.env.CI ? 2 : 1,
  timeout: 60_000,
  // Each project has its own report and results folder, so a later run does not clear an earlier one's diffs.
  reporter: process.env.CI ? [['list'], ['html', { outputFolder: process.env.AIPLEX_PW_REPORT ?? 'e2e/out/pw-report', open: 'never' }]] : [['list']],
  // One file per screen, shared by both projects' platforms; the visual project only runs on Linux.
  snapshotPathTemplate: '{testDir}/__screenshots__/{arg}-{platform}{ext}',
  expect: {
    timeout: 10_000,
    toHaveScreenshot: { animations: 'disabled', caret: 'hide', scale: 'css', maxDiffPixelRatio: 0.001 },
  },
  use: { trace: 'retain-on-failure', screenshot: 'only-on-failure' },
  projects: [
    { name: 'smoke', testMatch: /smoke\.spec\.mjs$/, outputDir: 'e2e/out/pw-results/smoke' },
    { name: 'visual', testMatch: /visual\.spec\.mjs$/, outputDir: 'e2e/out/pw-results/visual' },
  ],
})
