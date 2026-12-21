import { useCallback, useEffect, useState } from 'preact/hooks'

export type ThemeMode = 'system' | 'light' | 'dark'

const STORAGE_KEY = 'kapi-theme'
const CHANGE_EVENT = 'kapi-theme-change'

export function normalizeThemeMode(raw: unknown): ThemeMode {
  if (raw === 'light' || raw === 'dark') {
    return raw
  }
  return 'system'
}

export function readThemeMode(): ThemeMode {
  try {
    return normalizeThemeMode(window.localStorage.getItem(STORAGE_KEY))
  } catch {
    return 'system'
  }
}

function syncDOM(mode: ThemeMode): void {
  const root = document.documentElement
  if (mode === 'system') {
    delete root.dataset.theme
  } else {
    root.dataset.theme = mode
  }

  const meta = document.querySelector('meta[name="color-scheme"]')
  if (meta) {
    meta.setAttribute('content', mode === 'system' ? 'dark light' : mode)
  }
}

export function applyThemeMode(mode: ThemeMode): void {
  const normalized = normalizeThemeMode(mode)
  try {
    if (normalized === 'system') {
      window.localStorage.removeItem(STORAGE_KEY)
    } else {
      window.localStorage.setItem(STORAGE_KEY, normalized)
    }
  } catch {
    // Ignore storage errors (private browsing, quota limits).
  }

  syncDOM(normalized)
  window.dispatchEvent(new CustomEvent(CHANGE_EVENT))
}

export function useThemeMode(): [ThemeMode, (mode: ThemeMode) => void] {
  const [mode, setMode] = useState<ThemeMode>(() => readThemeMode())

  useEffect(() => {
    const sync = () => setMode(normalizeThemeMode(document.documentElement.dataset.theme))
    const onStorage = (e: StorageEvent) => {
      if (e.key === null || e.key === STORAGE_KEY) {
        const next = readThemeMode()
        syncDOM(next)
        window.dispatchEvent(new CustomEvent(CHANGE_EVENT))
      }
    }
    window.addEventListener(CHANGE_EVENT, sync)
    window.addEventListener('storage', onStorage)
    return () => {
      window.removeEventListener(CHANGE_EVENT, sync)
      window.removeEventListener('storage', onStorage)
    }
  }, [])

  const update = useCallback((next: ThemeMode) => {
    applyThemeMode(next)
    setMode(normalizeThemeMode(next))
  }, [])

  return [mode, update]
}

export function useResolvedThemeVersion(): number {
  const [version, setVersion] = useState(0)

  useEffect(() => {
    const bump = () => setVersion((v) => v + 1)
    window.addEventListener(CHANGE_EVENT, bump)
    const mq = window.matchMedia ? window.matchMedia('(prefers-color-scheme: light)') : null
    if (mq) {
      mq.addEventListener('change', bump)
    }
    return () => {
      window.removeEventListener(CHANGE_EVENT, bump)
      if (mq) {
        mq.removeEventListener('change', bump)
      }
    }
  }, [])

  return version
}
