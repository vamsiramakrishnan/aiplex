import { useState, type FormEvent } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useAuth } from '../hooks/useAuth'
import { Button, Code, Field, Notice, Panel, textareaClass } from '../components/ui'
import logoLight from '../brand/aiplex-lockup-horizontal.svg'
import logoReversed from '../brand/aiplex-lockup-horizontal-reversed.svg'

export default function Login() {
  const [token, setToken] = useState('')
  const [error, setError] = useState('')
  const { login, verifying, error: sessionError } = useAuth()
  const navigate = useNavigate()
  const location = useLocation()

  async function handleSubmit(e: FormEvent) {
    e.preventDefault()
    const raw = token.trim()
    if (!raw) {
      setError('Enter a token.')
      return
    }

    try {
      await login(raw)
      const from = location.state?.from?.pathname as string | undefined
      navigate(from?.startsWith('/') && !from.startsWith('//') ? from : '/overview', { replace: true })
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Sign in failed.')
    }
  }

  // The theme is applied to the document before the first render (theme.ts), so read it from there.
  const dark = document.documentElement.classList.contains('dark')

  return (
    <main className="flex min-h-screen items-center justify-center bg-surface px-4 text-sm text-fg">
      <div className="w-full max-w-md">
        <Panel className="space-y-6 !p-8">
          <div className="space-y-2 text-center">
            <h1 className="flex justify-center">
              <img src={dark ? logoReversed : logoLight} alt="AIPlex" className="h-10 w-auto" />
            </h1>
            <p className="text-sm text-muted">
              A control plane for agent interactions across models, tools, agents and skills
            </p>
          </div>

          <form onSubmit={handleSubmit} className="space-y-4">
            <Field label="Bearer token">
              {(c) => (
                <textarea
                  {...c}
                  rows={4}
                  value={token}
                  onChange={(e) => {
                    setToken(e.target.value)
                    setError('')
                  }}
                  placeholder="Paste your JWT token here…"
                  className={textareaClass}
                />
              )}
            </Field>
            {(error || sessionError) && <Notice tone="denied" role="alert">{error || sessionError}</Notice>}
            <Button type="submit" variant="primary" disabled={verifying} className="w-full">
              {verifying ? 'Verifying identity…' : 'Sign in'}
            </Button>
          </form>

          <div className="space-y-1 rounded-md border border-line bg-surface p-3 text-xs text-muted">
            <p className="font-medium text-fg">Sign in without a token</p>
            <p>
              Behind Google Cloud IAP or an authenticated reverse proxy, AIPlex signs you in automatically without pasting a token. For local development, open the Console URL printed by <Code>aiplex dev</Code>, or obtain a token via <Code>aiplex dev env</Code>.
            </p>
          </div>
        </Panel>
      </div>
    </main>
  )
}
