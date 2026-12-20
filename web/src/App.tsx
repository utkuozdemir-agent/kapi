import { useCallback, useRef, useState, useEffect } from 'preact/hooks'

import type { Status } from './api'
import { Header } from './components/Header'
import { PortalHeader } from './components/PortalHeader'
import { PortalStatusStrip } from './components/PortalStatusStrip'
import { PortalTabs } from './components/PortalTabs'
import { StatusStrip } from './components/StatusStrip'
import { Tabs } from './components/Tabs'
import { ToastStack, type ToastItem } from './components/Toast'
import type { MemberStatus } from './portalApi'
import { usePortalStatusPoller } from './portalState'
import { useRoute } from './router'
import { isPortalScope } from './scope'
import { useNow, useStatusPoller } from './state'
import { ActivityView } from './views/ActivityView'
import { ModelsView } from './views/ModelsView'
import { OverviewView } from './views/OverviewView'
import { PortalOverviewView } from './views/PortalOverviewView'
import { SettingsView } from './views/SettingsView'
import { UsersView } from './views/UsersView'

type UsageComp = (props: {
  status?: Status
  portalStatus?: MemberStatus
  search: string
  onNavigate: (to: string, replace?: boolean) => void
}) => preact.JSX.Element

function LazyUsageView(props: {
  status?: Status
  portalStatus?: MemberStatus
  search: string
  onNavigate: (to: string, replace?: boolean) => void
}) {
  const [Comp, setComp] = useState<UsageComp | null>(null)
  useEffect(() => {
    let active = true
    void import('./views/UsageView').then((mod) => {
      if (active) {
        setComp(() => mod.UsageView)
      }
    })
    return () => {
      active = false
    }
  }, [])
  if (!Comp) {
    return (
      <section class="panel">
        <div class="empty-state">Loading Usage analytics...</div>
      </section>
    )
  }
  return <Comp {...props} />
}

function useToasts() {
  const [toasts, setToasts] = useState<ToastItem[]>([])
  const toastIdRef = useRef(0)

  const dismissToast = useCallback((id: number) => {
    setToasts((prev) => prev.filter((item) => item.id !== id))
  }, [])

  const notify = useCallback((kind: 'ok' | 'info' | 'err', message: string) => {
    const id = ++toastIdRef.current
    setToasts((prev) => [...prev.slice(-3), { id, kind, message }])
    window.setTimeout(() => {
      setToasts((prev) => prev.filter((item) => item.id !== id))
    }, 4500)
  }, [])

  return { toasts, dismissToast, notify }
}

function PortalApp() {
  const { route, navigate } = useRoute(true)
  const { status, error, serverOffsetMs, refresh } = usePortalStatusPoller()
  const nowMs = useNow(1000) + serverOffsetMs
  const { toasts, dismissToast, notify } = useToasts()

  if (!status) {
    return (
      <main class="shell">
        <div class="panel">
          <div class="empty-state">
            {error ? (
              <span class="fail">Failed to load kapi portal: {error}</span>
            ) : (
              'Loading kapi...'
            )}
          </div>
        </div>
      </main>
    )
  }

  return (
    <main class="shell">
      <PortalHeader status={status} onNavigate={navigate} onNotify={notify} />
      <PortalStatusStrip status={status} nowMs={nowMs} onRefresh={refresh} onNotify={notify} />
      <PortalTabs active={route.path} onNavigate={navigate} />

      {error && (
        <div class="holds-strip" role="alert">
          <div class="hold-chip">
            <span class="badge fail">OFFLINE</span>
            <span>Lost contact with kapi: {error}</span>
          </div>
        </div>
      )}

      {route.path === '/' && (
        <PortalOverviewView status={status} nowMs={nowMs} onNavigate={navigate} />
      )}
      {route.path === '/activity' && (
        <ActivityView portalStatus={status} search={route.search} nowMs={nowMs} onNavigate={navigate} />
      )}
      {route.path === '/usage' && (
        <LazyUsageView portalStatus={status} search={route.search} onNavigate={navigate} />
      )}

      <footer class="footer">kapi {status.version}</footer>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </main>
  )
}

function AdminApp() {
  const { route, navigate } = useRoute(false)
  const { status, error, version, serverOffsetMs, refresh } = useStatusPoller()
  const nowMs = useNow(1000) + serverOffsetMs
  const { toasts, dismissToast, notify } = useToasts()

  if (!status) {
    return (
      <main class="shell">
        <div class="panel">
          <div class="empty-state">
            {error ? (
              <span class="fail">Failed to load kapi status: {error}</span>
            ) : (
              'Loading kapi...'
            )}
          </div>
        </div>
      </main>
    )
  }

  return (
    <main class="shell">
      <Header status={status} onNavigate={navigate} onRefresh={refresh} onNotify={notify} />
      <StatusStrip status={status} nowMs={nowMs} onRefresh={refresh} onNotify={notify} />
      <Tabs
        active={route.path}
        userCount={status.users.length}
        modelCount={status.models.length}
        staleCount={status.stale_models.length}
        dashboardUrl={status.ui?.dashboard_url}
        onNavigate={navigate}
      />

      {error && (
        <div class="holds-strip" role="alert">
          <div class="hold-chip">
            <span class="badge fail">OFFLINE</span>
            <span>Lost contact with kapi: {error}</span>
          </div>
        </div>
      )}

      {route.path === '/' && (
        <OverviewView
          status={status}
          version={version}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/users' && (
        <UsersView
          status={status}
          nowMs={nowMs}
          onNavigate={navigate}
          onRefresh={refresh}
          onNotify={notify}
        />
      )}
      {route.path === '/models' && (
        <ModelsView status={status} nowMs={nowMs} onRefresh={refresh} onNotify={notify} />
      )}
      {route.path === '/activity' && (
        <ActivityView status={status} search={route.search} nowMs={nowMs} onNavigate={navigate} />
      )}
      {route.path === '/usage' && (
        <LazyUsageView status={status} search={route.search} onNavigate={navigate} />
      )}
      {route.path === '/settings' && <SettingsView status={status} />}

      <footer class="footer">kapi {status.version}</footer>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </main>
  )
}

const PORTAL = isPortalScope()

export function App() {
  return PORTAL ? <PortalApp /> : <AdminApp />
}
