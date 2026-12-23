import { appURL } from '../base'
import type { RoutePath } from '../router'

interface PortalTabsProps {
  active: RoutePath
  onNavigate: (to: string) => void
}

interface TabDef {
  path: RoutePath
  label: string
}

const PORTAL_TABS: TabDef[] = [
  { path: '/', label: 'Overview' },
  { path: '/activity', label: 'My Activity' },
  { path: '/usage', label: 'Usage & Team' },
  { path: '/connect', label: 'Connect' },
]

export function PortalTabs({ active, onNavigate }: PortalTabsProps) {
  return (
    <nav class="tabs" aria-label="Member portal sections">
      {PORTAL_TABS.map((tab) => {
        const isActive = active === tab.path
        return (
          <a
            key={tab.path}
            href={appURL(tab.path)}
            class={`tab ${isActive ? 'active' : ''}`}
            aria-current={isActive ? 'page' : undefined}
            onClick={(e) => {
              e.preventDefault()
              onNavigate(tab.path)
            }}
          >
            <span>{tab.label}</span>
          </a>
        )
      })}
    </nav>
  )
}
