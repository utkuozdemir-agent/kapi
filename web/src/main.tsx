import { render } from 'preact'

import { App } from './App'
import './styles.css'

async function main() {
  if (import.meta.env.MODE === 'demo') {
    const { startDemo } = await import('./demo')
    await startDemo()
  }
  const root = document.getElementById('app')
  if (root) {
    render(<App />, root)
  }
}

void main()
