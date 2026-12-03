import type { IdentityStep } from '../api/agentIdentity'
import { CodeBlock } from './ui'

/** A rendered setup step's code block with a copy button. */
export function StepCode({ step }: { step: IdentityStep }) {
  if (!step.content) return null
  return (
    <div className="mt-1" data-language={step.language}>
      <CodeBlock copyText={step.content} copyLabel={`code for ${step.title}`}><code>{step.content}</code></CodeBlock>
    </div>
  )
}

/** Ordered setup steps (title, description, optional copyable code). */
export function StepList({ steps, numbered }: { steps: IdentityStep[]; numbered?: boolean }) {
  return (
    <ol className={`space-y-3 ${numbered ? 'ml-5 list-decimal' : 'list-none'}`}>
      {steps.map((s, i) => (
        <li key={`${i}-${s.title}`}>
          <div className="text-sm font-medium text-fg">{s.title}</div>
          {s.description && <p className="text-xs text-muted">{s.description}</p>}
          <StepCode step={s} />
        </li>
      ))}
    </ol>
  )
}
