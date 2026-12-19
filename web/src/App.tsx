import { useCallback, useRef, useState } from 'preact/hooks'

import { Header } from './components/Header'
import { StatusStrip } from './components/StatusStrip'
import { Tabs } from './components/Tabs'
import { ToastStack, type ToastItem } from './components/Toast'
import { useRoute } from './router'
import { useNow, useStatusPoller } from './state'
import { ActivityView } from './views/ActivityView'
import { ModelsView } from './views/ModelsView'
import { OverviewView } from './views/OverviewView'
import { SettingsView } from './views/SettingsView'
import { UsersView } from './views/UsersView'

export function App() {
  const { route, navigate } = useRoute()
  const { status, error, version, serverOffsetMs, refresh } = useStatusPoller()
  const nowMs = useNow(1000) + serverOffsetMs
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
      {route.path === '/settings' && <SettingsView status={status} />}

      <footer class="footer">kapi {status.version}</footer>
      <ToastStack items={toasts} onDismiss={dismissToast} />
    </main>
  )
}
