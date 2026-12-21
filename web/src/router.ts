import { useCallback, useEffect, useState } from 'preact/hooks'

import { normalizeHash } from './urlState'

export type RoutePath = '/' | '/users' | '/models' | '/activity' | '/usage' | '/settings' | '/connect'

export interface RouteState {
  path: RoutePath
  search: string
  hash: string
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
    hash: normalizeHash(window.location.hash),
  }))

  useEffect(() => {
    const normalized = normalizePath(window.location.pathname, isPortal)
    const curHash = normalizeHash(window.location.hash)
    if (window.location.pathname !== normalized) {
      window.history.replaceState(null, '', `${normalized}${window.location.search}${curHash}`)
    }
    const sync = () => {
      setRoute({
        path: normalizePath(window.location.pathname, isPortal),
        search: window.location.search,
        hash: normalizeHash(window.location.hash),
      })
    }
    window.addEventListener('popstate', sync)
    window.addEventListener('hashchange', sync)
    return () => {
      window.removeEventListener('popstate', sync)
      window.removeEventListener('hashchange', sync)
    }
  }, [isPortal])

  const navigate = useCallback(
    (to: string, replace = false) => {
      const url = new URL(to, window.location.origin)
      const next: RouteState = {
        path: normalizePath(url.pathname, isPortal),
        search: url.search,
        hash: normalizeHash(url.hash),
      }
      const target = `${next.path}${next.search}${next.hash}`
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

export function useHashScroll(hash: string, ready = true) {
  useEffect(() => {
    if (!ready || !hash) {
      return
    }
    const id = hash.startsWith('#') ? hash.slice(1) : hash
    if (!id) {
      return
    }
    const raf = window.requestAnimationFrame(() => {
      const el = document.getElementById(id)
      if (el) {
        el.scrollIntoView({ behavior: 'smooth', block: 'start' })
      }
    })
    return () => window.cancelAnimationFrame(raf)
  }, [hash, ready])
}
