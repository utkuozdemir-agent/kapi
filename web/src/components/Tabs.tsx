import type { RoutePath } from '../router'

interface TabsProps {
  active: RoutePath
  userCount: number
  modelCount: number
  staleCount: number
  onNavigate: (to: string) => void
}

interface TabDef {
  path: RoutePath
  label: string
  count?: number
  warn?: boolean
}

export function Tabs({ active, userCount, modelCount, staleCount, onNavigate }: TabsProps) {
  const tabs: TabDef[] = [
    { path: '/', label: 'Overview' },
    { path: '/users', label: 'Users', count: userCount },
    { path: '/models', label: 'Models', count: modelCount + staleCount, warn: staleCount > 0 },
    { path: '/activity', label: 'Activity' },
    { path: '/settings', label: 'Settings' },
  ]

  return (
    <nav class="tabs" aria-label="Console sections">
      {tabs.map((tab) => {
        const isActive = active === tab.path
        return (
          <a
            key={tab.path}
            href={tab.path}
            class={`tab ${isActive ? 'active' : ''}`}
            aria-current={isActive ? 'page' : undefined}
            onClick={(e) => {
              e.preventDefault()
              onNavigate(tab.path)
            }}
          >
            <span>{tab.label}</span>
            {tab.count !== undefined && (
              <span class={`tab-count num ${tab.warn ? 'warn' : ''}`}>{tab.count}</span>
            )}
          </a>
        )
      })}
    </nav>
  )
}
