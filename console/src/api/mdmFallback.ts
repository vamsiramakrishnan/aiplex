import type { MDMOption } from './integrations'

/** Shown only until the MDM catalog loads (or when it cannot); the API's catalog is the source of truth. */
export const FALLBACK_MDM_TARGETS: MDMOption[] = [
  { id: 'jamf', label: 'Jamf Pro', description: '' },
  { id: 'kandji', label: 'Kandji', description: '' },
  { id: 'intune', label: 'Microsoft Intune', description: '' },
  { id: 'fleet', label: 'FleetDM / osquery', description: '' },
  { id: 'files', label: 'Raw system policy files', description: '' },
]

export const FALLBACK_MDM_CLIENTS: MDMOption[] = [
  { id: 'claude-code', label: 'Claude Code', description: '' },
  { id: 'codex', label: 'Codex', description: '' },
  { id: 'gemini-cli', label: 'Gemini CLI', description: '' },
  { id: 'antigravity', label: 'Antigravity', description: '' },
  { id: 'antigravity-acp', label: 'Antigravity ACP', description: '' },
  { id: 'branchyard', label: 'Branchyard', description: '' },
]
