import { useState, type FormEvent } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useAuth } from '../hooks/useAuth'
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
      setError('Please enter a token.')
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

  return (
    <main className="min-h-screen flex items-center justify-center bg-surface px-4">
      <div className="w-full max-w-md bg-canvas rounded-md p-8 border">
        <div className="mb-6 text-center">
          <h1 className="flex justify-center">
            <img src={logoLight} alt="AIPlex" className="h-10 w-auto dark:hidden" />
            <img src={logoReversed} alt="AIPlex" className="h-10 w-auto hidden dark:block" />
          </h1>
          <p className="text-sm text-muted mt-1">
            A control plane for agent interactions across models, tools, agents and skills
          </p>
        </div>

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label htmlFor="token" className="block text-sm font-medium text-fg mb-1">
              Bearer Token
            </label>
            <textarea
              id="token"
              rows={4}
              value={token}
              onChange={(e) => {
                setToken(e.target.value)
                setError('')
              }}
              placeholder="Paste your JWT token here..."
              className="w-full rounded-md border border-line bg-canvas px-3 py-2 text-sm text-fg placeholder:text-muted focus:outline-none focus:ring-2 focus:ring-brand-500 focus:border-transparent font-mono"
            />
          </div>

          {(error || sessionError) && (
            <p role="alert" className="text-sm text-status-denied-fg">{error || sessionError}</p>
          )}

          <button
            type="submit"
            disabled={verifying}
            className="w-full py-2.5 bg-brand-600 hover:bg-brand-700 text-brand-contrast text-sm font-medium rounded-md transition-colors"
          >
            {verifying ? 'Verifying identity…' : 'Sign In'}
          </button>
        </form>

        <div className="mt-6 rounded-md border border-line bg-surface p-3 text-xs text-muted space-y-1">
          <p className="font-medium text-fg">Zero-token enterprise sign-in</p>
          <p>
            Behind Google Cloud IAP or an authenticated reverse proxy, AIPlex signs you in automatically without pasting a token. For local development, open the Console URL printed by <code className="font-mono">aiplex dev</code>, or obtain a token via <code className="font-mono">aiplex dev env</code>.
          </p>
        </div>
      </div>
    </main>
  )
}
