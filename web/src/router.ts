import { useCallback, useEffect, useState } from 'preact/hooks'

export type RoutePath = '/' | '/users' | '/models' | '/activity' | '/usage' | '/settings' | '/connect'

export interface RouteState {
  path: RoutePath
  search: string
}

export function normalizePath(raw: string, isPortal: boolean): RoutePath {
  if (isPortal) {
    switch (raw) {
      case '/activity':
        return '/activity'
      case '/usage':
        return '/usage'
      case '/connect':
        return '/connect'
      default:
        return '/'
    }
  }
  switch (raw) {
    case '/users':
      return '/users'
    case '/models':
      return '/models'
    case '/activity':
      return '/activity'
    case '/usage':
      return '/usage'
    case '/connect':
      return '/connect'
    case '/settings':
      return '/settings'
    default:
      return '/'
  }
}

export function useRoute(isPortal = false) {
  const [route, setRoute] = useState<RouteState>(() => ({
    path: normalizePath(window.location.pathname, isPortal),
    search: window.location.search,
  }))

  useEffect(() => {
    const normalized = normalizePath(window.location.pathname, isPortal)
    if (window.location.pathname !== normalized) {
      window.history.replaceState(null, '', `${normalized}${window.location.search}`)
    }
    const onPop = () => {
      setRoute({
        path: normalizePath(window.location.pathname, isPortal),
        search: window.location.search,
      })
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [isPortal])

  const navigate = useCallback(
    (to: string, replace = false) => {
      const url = new URL(to, window.location.origin)
      const next: RouteState = {
        path: normalizePath(url.pathname, isPortal),
        search: url.search,
      }
      const target = `${next.path}${next.search}`
      if (replace) {
        window.history.replaceState(null, '', target)
      } else {
        window.history.pushState(null, '', target)
      }
      setRoute(next)
    },
    [isPortal],
  )

  return { route, navigate }
}
