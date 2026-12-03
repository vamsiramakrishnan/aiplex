import { createContext, useContext, useState, useCallback, useMemo, type ReactNode } from 'react'
import { Button } from './ui'

type ToastType = 'success' | 'error'

interface ToastItem {
  id: number
  type: ToastType
  message: string
}

interface ToastContextValue {
  success: (message: string) => void
  error: (message: string) => void
}

const ToastContext = createContext<ToastContextValue | null>(null)

let nextId = 0

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<ToastItem[]>([])

  const remove = useCallback((id: number) => {
    setToasts((prev) => prev.filter((t) => t.id !== id))
  }, [])

  const add = useCallback(
    (type: ToastType, message: string) => {
      const id = nextId++
      setToasts((prev) => [...prev, { id, type, message }])
      // An error stays until it is dismissed, so it cannot vanish before it is read.
      if (type === 'success') setTimeout(() => remove(id), 4000)
    },
    [remove],
  )

  const value = useMemo<ToastContextValue>(
    () => ({
      success: (msg: string) => add('success', msg),
      error: (msg: string) => add('error', msg),
    }),
    [add],
  )

  return (
    <ToastContext.Provider value={value}>
      {children}
      <div className="pointer-events-none fixed inset-x-4 bottom-4 z-50 flex flex-col gap-2 sm:left-auto sm:w-96">
        {/* Two live regions that stay mounted, so a toast added to them is announced. */}
        <div aria-live="polite" className="flex flex-col gap-2">
          {toasts.filter((t) => t.type === 'success').map((t) => <ToastMessage key={t.id} toast={t} onDismiss={() => remove(t.id)} />)}
        </div>
        <div aria-live="assertive" className="flex flex-col gap-2">
          {toasts.filter((t) => t.type === 'error').map((t) => <ToastMessage key={t.id} toast={t} onDismiss={() => remove(t.id)} />)}
        </div>
      </div>
    </ToastContext.Provider>
  )
}

function ToastMessage({ toast, onDismiss }: { toast: ToastItem; onDismiss: () => void }) {
  const tone = toast.type === 'success'
    ? 'border-status-ok-fg bg-status-ok-bg text-status-ok-fg'
    : 'border-status-denied-fg bg-status-denied-bg text-status-denied-fg'

  return (
    <div
      role={toast.type === 'error' ? 'alert' : 'status'}
      className={`pointer-events-auto flex items-center gap-3 rounded-md border py-2 pl-4 pr-2 text-sm shadow-lg ${tone}`}
    >
      <span className="flex-1">{toast.message}</span>
      <Button variant="ghost" size="sm" onClick={onDismiss} aria-label="Dismiss" className="!text-current">Dismiss</Button>
    </div>
  )
}

export function useToast(): ToastContextValue {
  const ctx = useContext(ToastContext)
  if (!ctx) throw new Error('useToast must be used within ToastProvider')
  return ctx
}
