import { useState } from 'react'
import { ACCESS_POINT_ID } from '../api/accessPoints'
import type { ConnectInfo } from '../api/overview'
import { Code, Notice, Panel, Section, checkboxClass } from './ui'

// Mirrors internal/harness/registry.go. Only literal, supported client names
// and canonical access point IDs may appear in a copyable shell command.
const WRITABLE = new Set(['claude-code', 'codex', 'gemini-cli', 'antigravity', 'branchyard'])

function Command({ action, command }: { action: 'Preview' | 'Apply' | 'Verify'; command: string }) {
  return (
    <div className="space-y-1">
      <dt className="text-xs font-medium text-muted">{action} {action === 'Verify' ? 'client files' : 'changes'}</dt>
      <dd><Code key={command} copyText={command} copyLabel={`${action.toLowerCase()} command`}>{command}</Code></dd>
    </div>
  )
}

/** An offline command builder. The CLI owns validation, the diff, backups and confirmation. */
export default function ConnectSetup({ details }: { details: ConnectInfo }) {
  const { access_point_id: id, client, base_urls: urls } = details
  const [project, setProject] = useState(client === 'branchyard')
  const [helper, setHelper] = useState(false)
  if (!WRITABLE.has(client) || !ACCESS_POINT_ID.test(id)) return null

  const supportsHelper = (client === 'branchyard' && id.length <= 64) || (client === 'codex' && !!urls?.openai) ||
    (client === 'claude-code' && !!urls?.anthropic)
  const scope = client === 'branchyard' && !project ? ' --scope user'
    : client !== 'branchyard' && project ? ' --scope project' : ''
  const command = (flag: '--write' | '--check') => `aiplex connect ${id} --client ${client} ${flag}${scope}${supportsHelper && helper ? ' --token-helper' : ''}`
  return (
    <Panel>
      <Section level={3} title="Set up with the CLI" description="Sign in to this deployment in your terminal. Check the preview before applying changes.">
        {client === 'antigravity' && (
          <Notice tone="warning" role="note">This adds the read-only AIPlex MCP server only. Configure model routing separately. Google sign-in stays unchanged.</Notice>
        )}
        {client === 'gemini-cli' && (urls?.genai || urls?.businessaicode) && (
          <Notice tone="warning" role="note">Apply the environment variables printed by the CLI to route model requests. This selects API key authentication in Gemini CLI.</Notice>
        )}
        <div className="flex flex-wrap gap-x-5 gap-y-2">
          {client !== 'codex' && (
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" className={checkboxClass} checked={project} onChange={e => setProject(e.target.checked)} />
              Use project settings
            </label>
          )}
          {supportsHelper && (
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" className={checkboxClass} checked={helper} onChange={e => setHelper(e.target.checked)} />
              Use a token helper
            </label>
          )}
        </div>
        {client === 'branchyard' && (
          <p className="text-xs text-muted">{project ? 'Run in the directory containing branchyard.toml.' : 'Writes to ~/.config/branchyard/config.toml.'}</p>
        )}
        {supportsHelper && helper && <p className="text-xs text-muted">Sign in to a saved CLI context and keep aiplex on the client’s PATH for token refresh.</p>}
        <dl className="space-y-3">
          <Command action="Preview" command={command('--write') + ' --dry-run'} />
          <Command action="Apply" command={command('--write')} />
          <Command action="Verify" command={command('--check')} />
        </dl>
        <p className="text-xs text-muted">Complete any steps the CLI prints. Review the latest backup for this client with <Code copyText={`aiplex connect --undo --client ${client} --dry-run`} copyLabel="restore preview command">aiplex connect --undo --client {client} --dry-run</Code></p>
      </Section>
    </Panel>
  )
}
