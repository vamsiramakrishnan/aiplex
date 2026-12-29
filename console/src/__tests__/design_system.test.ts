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

type RuleId = 'palette' | 'dark' | 'headings' | 'buttons' | 'arbitrary' | 'shape' | 'important' | 'sentence-case'

// Files not yet converted to console/DESIGN.md. Remove a file when you convert it; the lists only shrink.
const PENDING: Record<RuleId, string[]> = {
  palette: [
  ],
  dark: [
  ],
  headings: [
  ],
  buttons: [
  ],
  arbitrary: [
  ],
  shape: [
  ],
  important: [
  ],
  'sentence-case': [
  ],
}

const PALETTE = /\b(?:text|bg|border|divide|ring|outline|placeholder|from|via|to|fill|stroke|accent|decoration|shadow)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}\b/
const BW = /\b(?:text|bg|border|divide|ring|from|via|to)-(?:white|black)\b/
const DARK = /(^|[\s"'`{])dark:/
const HEADING = /<h[1-4]\b/
const BUTTON = /<button\b/
// A class token sits between whitespace, a quote, a backtick or a variant colon and the next of those, so a
// regular expression such as /^principal-[0-9a-f]{64}$/ is not mistaken for one.
const ARBITRARY = [/(?<=^|[\s"'`:{])!?-?[a-z][a-z0-9-]*-\[[^\]\s]+\](?=$|[\s"'`}])/m, /\[&[^\]\s]*\]:/]
const BAD_RADIUS = /(?<![\w-])rounded(?:-(?:sm|lg|xl|2xl|3xl))?(?![\w-])/
const SHADOW = /(?<![\w-])shadow(?:-[a-z0-9]+)?(?![\w-])/
const UPPERCASE = /(?<![\w-])uppercase(?![\w-])/
// An !important override such as !p-8 or hover:!bg-surface: a primitive needs a variant instead.
const IMPORTANT = /(?:^|\s|:)!-?[a-z]/m

const PROPER_NOUNS = new Set([
  'Google', 'Anthropic', 'OpenAI', 'Gemini', 'Claude', 'Codex', 'Copilot', 'Foundry', 'Azure', 'Microsoft', 'Entra',
  'Bedrock', 'Vertex', 'Kubernetes', 'Envoy', 'Helm', 'Terraform', 'Firestore', 'Jamf', 'Kandji', 'Intune',
  'Grafana', 'Prometheus', 'Docker', 'Python', 'Go', 'Node', 'Slack', 'GitHub', 'Okta', 'Antigravity', 'Amazon',
  'AWS', 'Cursor', 'Windsurf', 'Zed', 'Linux', 'Windows', 'Mac', 'Apple',
])
// "Desktop" is a proper noun only in "Claude Desktop", and "Cloud" only in "Google Cloud".
const titleCaseWords = (text: string): string[] => text
  .split(/[.!?:]\s*/)
  .flatMap((sentence) => {
    const words = sentence.trim().split(/\s+/).map((w) => w.replace(/^[^A-Za-z]+|(?<=[A-Za-z])[^A-Za-z]+$/g, ''))
    return words.flatMap((w, i) => {
      if (i === 0 || !/^[A-Z][a-z]+$/.test(w) || PROPER_NOUNS.has(w)) return []
      if (w === 'Desktop' && words[i - 1] === 'Claude') return []
      if (w === 'Cloud' && words[i - 1] === 'Google') return []
      return [w]
    })
  })

// The string literals of a file that read as class lists: every word is a lowercase class-like token. The shape
// rule looks only at these, so copy such as "three uppercase letters" or "rounded to the nearest cent" is not
// mistaken for a class.
const CLASS_TOKEN = /^!?-?[a-z0-9][a-z0-9:!\-[\]/.%#&_()>~+*=,]*$/
const classStrings = (text: string): string => [...text.matchAll(/"([^"\n]*)"|'([^'\n]*)'|`([^`]*)`/g)]
  .map((m) => (m[1] ?? m[2] ?? m[3]).replace(/\$\{[^}]*\}/g, ' ').trim())
  .filter((s) => s !== '' && s.split(/\s+/).every((t) => CLASS_TOKEN.test(t)))
  .join('\n')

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
    const classes = classStrings(text)
    const out: string[] = []
    if (BAD_RADIUS.test(classes)) out.push('radius')
    if (!/^components\/(CommandPalette|Toast)\.tsx$/.test(rel) && SHADOW.test(classes)) out.push('shadow')
    if (UPPERCASE.test(classes)) out.push('uppercase')
    return out
  },
  important: (rel, text) => (inUi(rel) ? [] : IMPORTANT.test(classStrings(text)) ? ['! override'] : []),
  'sentence-case': (rel, text) => labelStrings(rel, text).map((s) => `"${s}"`),
}

const RULE_TEXT: Record<RuleId, string> = {
  palette: 'uses a raw palette colour; use the semantic roles',
  dark: 'uses a dark: variant; the roles follow the theme',
  headings: 'renders h1-h4; use PageHeader or Section',
  buttons: 'renders <button>; use Button from components/ui',
  arbitrary: 'uses an arbitrary class value; use a scale value or a ui component',
  shape: 'uses a radius other than rounded-md, a shadow, or uppercase',
  important: 'overrides a primitive with an !important class; add a variant to components/ui',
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

  it('looks for shape classes only in class lists, not in copy or regular expressions', () => {
    const shape = (text: string) => violations.shape('pages/X.tsx', text)
    expect(shape(`<p className="rounded-lg p-2">x</p>`)).toEqual(['radius'])
    expect(shape("const c = cond ? 'shadow-sm border' : 'border'")).toEqual(['shadow'])
    expect(shape('<span className={`uppercase ${tone}`}>x</span>')).toEqual(['uppercase'])
    expect(shape(`setError('Currency must be three uppercase letters')`)).toEqual([])
    expect(shape(`<Field hint="Shadow traffic is rounded to the nearest cent.">`)).toEqual([])
    expect(violations.arbitrary('pages/X.tsx', 'const id = /^principal-[0-9a-f]{64}$/')).toEqual([])
    expect(violations.arbitrary('pages/X.tsx', `<p className="text-[11px]">x</p>`)).toEqual(['arbitrary value'])
    expect(violations.important('pages/X.tsx', `<Panel className="!p-8">x</Panel>`)).toEqual(['! override'])
    expect(violations.important('pages/X.tsx', `<Button className="hover:!bg-ink-raised">x</Button>`)).toEqual(['! override'])
    expect(violations.important('pages/X.tsx', `toast.success('Saved!')`)).toEqual([])
  })

  it('checks sentence case on known cases', () => {
    expect(titleCaseWords('Add Provider')).toEqual(['Provider'])
    expect(titleCaseWords('Add provider')).toEqual([])
    expect(titleCaseWords('Claude Desktop setup')).toEqual([])
    expect(titleCaseWords('Sync from Google Cloud')).toEqual([])
    expect(titleCaseWords('Sync from Cloud')).toEqual(['Cloud'])
    expect(titleCaseWords('Done. Next Step')).toEqual(['Step'])
  })

  it('lets Td and Th decide alignment and wrapping, so cells share a baseline and identifiers keep to one line', () => {
    const bad = sources
      .filter(({ rel }) => !inUi(rel))
      .flatMap(({ rel, text }) => [...text.matchAll(/<(?:Td|Th)\b[^>]*className="[^"]*\b(?:align-top|break-all)\b/g)].map((m) => `${rel}: ${m[0].slice(0, 60)}`))
    expect(bad, 'Do not set align-top or break-all on a Td or Th. Use `Td mono wrap` for a value that must be read whole, or ShortId.').toEqual([])
  })

  it('uses status colour only through StatusBadge, Notice and the primitives', () => {
    const bad = sources
      .filter(({ rel }) => !inUi(rel) && !/(^|\/)(StatusBadge|Toast)\.tsx$/.test(rel))
      .flatMap(({ rel, text }) => [...text.matchAll(/status-[a-z]+-(?:fg|bg)\b|\btoneText\(/g)].map((m) => `${rel}: ${m[0]}`))
    expect(bad, 'Status colour belongs to StatusBadge, Notice and Field error (FieldError). Use one of them.').toEqual([])
  })

  it('reloads a list through ReloadButton, not a hand-built button', () => {
    const bad = sources
      .filter(({ rel }) => !inUi(rel))
      .flatMap(({ rel, text }) => [...text.matchAll(/'Reloading…' : 'Reload'|>Reload<\/Button>/g)].map((m) => `${rel}: ${m[0]}`))
    expect(bad, 'Use ReloadButton for the list reload. A conflict recovery is "Reload latest version".').toEqual([])
  })
})
