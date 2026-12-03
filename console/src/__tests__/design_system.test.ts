import { describe, expect, it } from 'vitest'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import path from 'node:path'

// Enforces console/DESIGN.md. Every rule scans the .tsx files under src (tests excluded) and fails on a new violation.
const root = path.resolve(__dirname, '..')
const files = (dir: string): string[] => readdirSync(dir).flatMap((f) => {
  const p = path.join(dir, f)
  if (statSync(p).isDirectory()) return f === '__tests__' ? [] : files(p)
  return /\.tsx$/.test(f) ? [p] : []
})
const sources = files(root)
  .map((f) => ({ rel: path.relative(root, f).split(path.sep).join('/'), text: readFileSync(f, 'utf8') }))
  .sort((a, b) => a.rel.localeCompare(b.rel))
const inUi = (rel: string) => rel.startsWith('components/ui/')

type RuleId = 'palette' | 'dark' | 'headings' | 'buttons' | 'arbitrary' | 'shape' | 'sentence-case'

// Files not yet converted to console/DESIGN.md. Remove a file when you convert it; the lists only shrink.
const PENDING: Record<RuleId, string[]> = {
  palette: [
    'components/AgentIdentities.tsx',
    'components/Layout.tsx',
    'components/QuotaPlanPanel.tsx',
    'components/SetupSteps.tsx',
    'components/Toast.tsx',
    'pages/Agents.tsx',
    'pages/AuditLog.tsx',
    'pages/Deploy.tsx',
    'pages/IntegrationsHub.tsx',
    'pages/Overview.tsx',
  ],
  dark: [
    'components/Layout.tsx',
    'pages/Login.tsx',
  ],
  headings: [
    'App.tsx',
    'components/AccessPointRoutingPanel.tsx',
    'components/AccessPointStrip.tsx',
    'components/AccessPointUsagePanel.tsx',
    'components/AgentIdentities.tsx',
    'components/ConnectWizard.tsx',
    'components/EndpointList.tsx',
    'components/ErrorBoundary.tsx',
    'components/Forbidden.tsx',
    'components/LedgerCosts.tsx',
    'components/ModelSurfaceEditor.tsx',
    'components/ModelSurfacesPanel.tsx',
    'components/OpenBatches.tsx',
    'components/QuotaPlanPanel.tsx',
    'components/RefreshGroups.tsx',
    'components/ScopeSelector.tsx',
    'components/SubjectDetailPanel.tsx',
    'components/SurfaceCapacityPanel.tsx',
    'components/ToolAuthEditor.tsx',
    'components/ToolConnectionCreate.tsx',
    'components/ToolConnectionDelete.tsx',
    'components/ToolConnectionTools.tsx',
    'components/ToolRulesDryRun.tsx',
    'components/ToolRulesPanel.tsx',
    'components/UserTokenTest.tsx',
    'components/YourAccess.tsx',
    'hooks/useModules.tsx',
    'pages/A2APlex.tsx',
    'pages/AccessPoints.tsx',
    'pages/Agents.tsx',
    'pages/Alerts.tsx',
    'pages/AuditLog.tsx',
    'pages/Budgets.tsx',
    'pages/ClientPlex.tsx',
    'pages/Dashboard.tsx',
    'pages/Deploy.tsx',
    'pages/Home.tsx',
    'pages/Hooks.tsx',
    'pages/InstanceDetail.tsx',
    'pages/IntegrationsHub.tsx',
    'pages/LLMPlex.tsx',
    'pages/MCPlex.tsx',
    'pages/NativeGovernance.tsx',
    'pages/Networking.tsx',
    'pages/Overview.tsx',
    'pages/Permissions.tsx',
    'pages/Platform.tsx',
    'pages/QuotaPlex.tsx',
    'pages/RoleBindings.tsx',
    'pages/Runs.tsx',
    'pages/SkillsPlex.tsx',
    'pages/Tenants.tsx',
    'pages/Usage.tsx',
    'pages/UsagePrices.tsx',
    'pages/UserIdentity.tsx',
  ],
  buttons: [
    'components/AccessPointForm.tsx',
    'components/AccessPointRoutingPanel.tsx',
    'components/AccessPointStrip.tsx',
    'components/AgentIdentities.tsx',
    'components/CommandPalette.tsx',
    'components/ConnectWizard.tsx',
    'components/ErrorBoundary.tsx',
    'components/Forbidden.tsx',
    'components/Layout.tsx',
    'components/ModelSurfaceEditor.tsx',
    'components/ModelSurfacesPanel.tsx',
    'components/OpenBatches.tsx',
    'components/QuotaPlanPanel.tsx',
    'components/RefreshGroups.tsx',
    'components/ScopeSelector.tsx',
    'components/SubjectDetailPanel.tsx',
    'components/SubjectsPanel.tsx',
    'components/SurfaceCapacityPanel.tsx',
    'components/Toast.tsx',
    'components/ToolAuthEditor.tsx',
    'components/ToolConnectionCreate.tsx',
    'components/ToolConnectionDelete.tsx',
    'components/ToolConnectionTools.tsx',
    'components/ToolConnectionsPanel.tsx',
    'components/ToolRulesDryRun.tsx',
    'components/ToolRulesPanel.tsx',
    'components/UsageError.tsx',
    'components/UserProviderForm.tsx',
    'components/UserTokenTest.tsx',
    'components/YourAccess.tsx',
    'pages/A2APlex.tsx',
    'pages/AccessPoints.tsx',
    'pages/Agents.tsx',
    'pages/Alerts.tsx',
    'pages/AuditLog.tsx',
    'pages/Budgets.tsx',
    'pages/ClientPlex.tsx',
    'pages/Dashboard.tsx',
    'pages/Deploy.tsx',
    'pages/Hooks.tsx',
    'pages/InstanceDetail.tsx',
    'pages/IntegrationsHub.tsx',
    'pages/LLMPlex.tsx',
    'pages/Login.tsx',
    'pages/MCPlex.tsx',
    'pages/NativeGovernance.tsx',
    'pages/Networking.tsx',
    'pages/Overview.tsx',
    'pages/Permissions.tsx',
    'pages/Platform.tsx',
    'pages/QuotaPlex.tsx',
    'pages/RoleBindings.tsx',
    'pages/Runs.tsx',
    'pages/SkillsPlex.tsx',
    'pages/Tenants.tsx',
    'pages/Usage.tsx',
    'pages/UsagePrices.tsx',
    'pages/UserIdentity.tsx',
  ],
  arbitrary: [
    'components/AccessPointForm.tsx',
    'components/AccessPointSummaryCard.tsx',
    'components/AgentIdentities.tsx',
    'components/CommandPalette.tsx',
    'components/Layout.tsx',
    'components/SurfaceCapacityPanel.tsx',
    'components/UserTokenTest.tsx',
    'components/YourAccess.tsx',
    'hooks/useAuth.tsx',
    'pages/Alerts.tsx',
    'pages/AuditLog.tsx',
    'pages/IntegrationsHub.tsx',
    'pages/Overview.tsx',
    'pages/Permissions.tsx',
    'pages/Platform.tsx',
    'pages/Runs.tsx',
    'pages/Tenants.tsx',
    'pages/Usage.tsx',
    'pages/UsagePrices.tsx',
    'pages/UserIdentity.tsx',
  ],
  shape: [
    'components/Layout.tsx',
    'pages/UsagePrices.tsx',
  ],
  'sentence-case': [
    'pages/InstanceDetail.tsx',
  ],
}

const PALETTE = /\b(?:text|bg|border|divide|ring|outline|placeholder|from|via|to|fill|stroke|accent|decoration|shadow)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}\b/
const BW = /\b(?:text|bg|border|divide|ring|from|via|to)-(?:white|black)\b/
const DARK = /(^|[\s"'`{])dark:/
const HEADING = /<h[1-4]\b/
const BUTTON = /<button\b/
const ARBITRARY = [/\b[a-z-]+-\[[^\]\s]+\]/, /\[&[^\]\s]*\]:/]
const BAD_RADIUS = /(?<![\w-])rounded(?:-(?:sm|lg|xl|2xl|3xl))?(?![\w-])/
const SHADOW = /(?<![\w-])shadow(?:-[a-z0-9]+)?(?![\w-])/
const UPPERCASE = /(?<![\w-])uppercase(?![\w-])/

const PROPER_NOUNS = new Set([
  'Google', 'Anthropic', 'OpenAI', 'Gemini', 'Claude', 'Codex', 'Copilot', 'Foundry', 'Azure', 'Microsoft', 'Entra',
  'Bedrock', 'Vertex', 'Kubernetes', 'Envoy', 'Helm', 'Terraform', 'Firestore', 'Jamf', 'Kandji', 'Intune',
  'Grafana', 'Prometheus', 'Docker', 'Python', 'Go', 'Node', 'Slack', 'GitHub', 'Okta', 'Antigravity', 'Amazon',
  'AWS', 'Cursor', 'Windsurf', 'Zed', 'Linux', 'Windows', 'Mac', 'Apple',
])
// "Desktop" is a proper noun only in "Claude Desktop".
const titleCaseWords = (text: string): string[] => text
  .split(/[.!?:]\s*/)
  .flatMap((sentence) => {
    const words = sentence.trim().split(/\s+/).map((w) => w.replace(/^[^A-Za-z]+|[^A-Za-z]+$/g, ''))
    return words.flatMap((w, i) => {
      if (i === 0 || !/^[A-Z][a-z]+$/.test(w) || PROPER_NOUNS.has(w)) return []
      if (w === 'Desktop' && words[i - 1] === 'Claude') return []
      return [w]
    })
  })

const OPEN_TAG = String.raw`(?:=>|[^>])*?`
const labelStrings = (rel: string, text: string): string[] => {
  const out: string[] = []
  for (const m of text.matchAll(new RegExp(String.raw`<(Button|LinkButton)\b${OPEN_TAG}>([^<>{}]+)</\1>`, 'g'))) out.push(m[2])
  for (const m of text.matchAll(new RegExp(String.raw`<(?:PageHeader|Section)\b${OPEN_TAG}\btitle=(?:"([^"]*)"|\{'([^']*)'\})`, 'g'))) out.push(m[1] ?? m[2])
  for (const m of text.matchAll(new RegExp(String.raw`<Th\b${OPEN_TAG}>([^<>{}]+)</Th>`, 'g'))) out.push(m[1])
  if (/<(?:Tabs|TabNav)\b/.test(text)) {
    for (const m of text.matchAll(/\blabel:\s*(['"])(.*?)\1/g)) out.push(m[2])
  }
  return out.filter((s) => titleCaseWords(s).length > 0)
}

const violations: Record<RuleId, (rel: string, text: string) => string[]> = {
  palette: (_rel, text) => [PALETTE, BW].flatMap((re) => (re.test(text) ? [re.source.slice(0, 40)] : [])),
  dark: (_rel, text) => (DARK.test(text) ? ['dark: variant'] : []),
  headings: (rel, text) => (inUi(rel) || rel === 'pages/Login.tsx' ? [] : HEADING.test(text) ? ['<h1-h4'] : []),
  buttons: (rel, text) => (inUi(rel) ? [] : BUTTON.test(text) ? ['<button'] : []),
  arbitrary: (rel, text) => (inUi(rel) ? [] : ARBITRARY.some((re) => re.test(text)) ? ['arbitrary value'] : []),
  shape: (rel, text) => {
    if (inUi(rel)) return []
    const out: string[] = []
    if (BAD_RADIUS.test(text)) out.push('radius')
    if (!/^components\/(CommandPalette|Toast)\.tsx$/.test(rel) && SHADOW.test(text)) out.push('shadow')
    if (UPPERCASE.test(text)) out.push('uppercase')
    return out
  },
  'sentence-case': (rel, text) => labelStrings(rel, text).map((s) => `"${s}"`),
}

const RULE_TEXT: Record<RuleId, string> = {
  palette: 'uses a raw palette colour; use the semantic roles',
  dark: 'uses a dark: variant; the roles follow the theme',
  headings: 'renders h1-h4; use PageHeader or Section',
  buttons: 'renders <button>; use Button from components/ui',
  arbitrary: 'uses an arbitrary class value; use a scale value or a ui component',
  shape: 'uses a radius other than rounded-md, a shadow, or uppercase',
  'sentence-case': 'has a Title Case label',
}

const offenders = (rule: RuleId): Map<string, string[]> => {
  const m = new Map<string, string[]>()
  for (const { rel, text } of sources) {
    const v = violations[rule](rel, text)
    if (v.length) m.set(rel, v)
  }
  return m
}

describe('Console follows console/DESIGN.md', () => {
  for (const rule of Object.keys(PENDING) as RuleId[]) {
    it(`[${rule}] ${RULE_TEXT[rule]}`, () => {
      const found = offenders(rule)
      const pending = new Set(PENDING[rule])
      const fresh = [...found].filter(([f]) => !pending.has(f)).map(([f, what]) => `${f}: ${what.join(', ')}`)
      expect(fresh, `[${rule}] These files break the rule (${RULE_TEXT[rule]}). Fix them as console/DESIGN.md says.`).toEqual([])
      const stale = PENDING[rule].filter((f) => !found.has(f))
      expect(stale, `[${rule}] These files in PENDING no longer violate the rule. Delete them from PENDING.`).toEqual([])
    })
  }

  it('keeps the PENDING lists sorted and free of duplicates', () => {
    for (const list of Object.values(PENDING)) expect(list).toEqual([...new Set(list)].sort())
  })

  it('checks sentence case on known cases', () => {
    expect(titleCaseWords('Add Provider')).toEqual(['Provider'])
    expect(titleCaseWords('Add provider')).toEqual([])
    expect(titleCaseWords('Claude Desktop setup')).toEqual([])
    expect(titleCaseWords('Done. Next Step')).toEqual(['Step'])
  })
})
