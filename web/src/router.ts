import { useCallback, useEffect, useState } from 'preact/hooks'

export type RoutePath = '/' | '/users' | '/models' | '/activity' | '/usage' | '/settings'

export interface RouteState {
  path: RoutePath
  search: string
}

function normalizePath(raw: string): RoutePath {
  switch (raw) {
    case '/users':
      return '/users'
    case '/models':
      return '/models'
    case '/activity':
      return '/activity'
    case '/usage':
      return '/usage'
    case '/settings':
      return '/settings'
    default:
      return '/'
  }
}

export function useRoute() {
  const [route, setRoute] = useState<RouteState>(() => ({
    path: normalizePath(window.location.pathname),
    search: window.location.search,
  }))

  useEffect(() => {
    const onPop = () => {
      setRoute({
        path: normalizePath(window.location.pathname),
        search: window.location.search,
      })
    }
    window.addEventListener('popstate', onPop)
    return () => window.removeEventListener('popstate', onPop)
  }, [])

  const navigate = useCallback((to: string, replace = false) => {
    const url = new URL(to, window.location.origin)
    const next: RouteState = {
      path: normalizePath(url.pathname),
      search: url.search,
    }
    const target = `${next.path}${next.search}`
    if (replace) {
      window.history.replaceState(null, '', target)
    } else {
      window.history.pushState(null, '', target)
    }
    setRoute(next)
  }, [])

  return { route, navigate }
}
