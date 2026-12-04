import { Component, type ReactNode } from 'react'
import { Button, PageHeader } from './ui'

interface Props {
  children: ReactNode
}

interface State {
  hasError: boolean
  error: Error | null
}

export default class ErrorBoundary extends Component<Props, State> {
  state: State = { hasError: false, error: null }

  static getDerivedStateFromError(error: Error): State {
    return { hasError: true, error }
  }

  render() {
    if (this.state.hasError) {
      return (
        <div className="flex min-h-screen items-center justify-center bg-canvas px-4 text-fg">
          <div className="w-full max-w-md">
            <PageHeader
              title="Something went wrong"
              description={this.state.error?.message || 'An unexpected error occurred.'}
              actions={
                <Button
                  variant="primary"
                  onClick={() => {
                    this.setState({ hasError: false, error: null })
                    window.location.href = '/'
                  }}
                >
                  Go to overview
                </Button>
              }
            />
          </div>
        </div>
      )
    }
    return this.props.children
  }
}
