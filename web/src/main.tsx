import { render } from 'preact'
import { useEffect, useState } from 'preact/hooks'

import { getStatus, type Status } from './api'

function App() {
  const [status, setStatus] = useState<Status | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const controller = new AbortController()
    getStatus(controller.signal)
      .then(setStatus)
      .catch((err: unknown) => {
        if (controller.signal.aborted) {
          return
        }
        setError(err instanceof Error ? err.message : String(err))
      })
    return () => controller.abort()
  }, [])

  if (error) {
    return <main><h1>kapi</h1><p>Failed to load status: {error}</p></main>
  }

  if (!status) {
    return <main><h1>kapi</h1><p>Loading...</p></main>
  }

  return (
    <main>
      <h1>kapi {status.version}</h1>
      <p>{status.users.length} users, {status.models.length} models</p>
    </main>
  )
}

const root = document.getElementById('app')
if (root) {
  render(<App />, root)
}
