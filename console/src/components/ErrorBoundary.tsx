import { Component, type ReactNode } from 'react'
import { Button, PageHeader } from './ui'

interface Props {
  children: ReactNode
  inline?: boolean
}

// A failed screen (including a stale chunk after a deploy) leaves the rest
// of the workspace usable. A reload fetches the new HTML and chunk map.
// Never put a thrown message, stack or a request URL in the rendered page.
export default class ErrorBoundary extends Component<Props, { failed: boolean }> {
  state = { failed: false }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  render() {
    if (!this.state.failed) return this.props.children
    return (
      <div role="alert" className={this.props.inline ? '' : 'flex min-h-screen items-center justify-center bg-canvas px-4 text-fg'}>
        <PageHeader
          title="Could not open this screen"
          description="Reload to get the latest Console. If this happens again, go back to the overview."
          actions={<>
            <Button variant="primary" onClick={() => window.location.reload()}>Reload screen</Button>
            <Button onClick={() => window.location.assign('/')}>Go to overview</Button>
          </>}
        />
      </div>
    )
  }
}
