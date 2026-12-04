import { Button } from './Button'

/** Reloads the data a section lists: secondary, "Reloading…" and disabled while `fetching`. Put it in the section's actions. */
export function ReloadButton({ onClick, fetching, label = 'Reload' }: { onClick: () => void; fetching?: boolean; label?: string }) {
  return <Button onClick={onClick} disabled={fetching}>{fetching ? 'Reloading…' : label}</Button>
}
