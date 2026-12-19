import { useCallback, useEffect, useRef, useState } from 'preact/hooks'

import { getSession, getStatus, type Session, type Status } from './api'

const POLL_INTERVAL_MS = 5000

export function useNow(intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), intervalMs)
    return () => window.clearInterval(id)
  }, [intervalMs])

  return now
}

export function useStatusPoller() {
  const [status, setStatus] = useState<Status | null>(null)
  const [session, setSession] = useState<Session | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [version, setVersion] = useState(0)
  const [serverOffsetMs, setServerOffsetMs] = useState(0)
  const genRef = useRef(0)
  const inflightRef = useRef<AbortController | null>(null)

  const refresh = useCallback(async () => {
    const gen = ++genRef.current
    inflightRef.current?.abort()
    const controller = new AbortController()
    inflightRef.current = controller

    try {
      const next = await getStatus(controller.signal)
      if (gen !== genRef.current) {
        return
      }
      const parsedNow = Date.parse(next.now)
      if (!Number.isNaN(parsedNow)) {
        setServerOffsetMs(parsedNow - Date.now())
      }
      setStatus(next)
      setError(null)
      setVersion((v) => v + 1)
    } catch (err: unknown) {
      if (controller.signal.aborted || gen !== genRef.current) {
        return
      }
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [])

  useEffect(() => {
    const controller = new AbortController()
    getSession(controller.signal)
      .then(setSession)
      .catch(() => {
        // Non-fatal: admin listener defaults to admin scope.
      })
    return () => controller.abort()
  }, [])

  useEffect(() => {
    void refresh()

    const tick = () => {
      if (!document.hidden) {
        void refresh()
      }
    }

    const timer = window.setInterval(tick, POLL_INTERVAL_MS)
    document.addEventListener('visibilitychange', tick)

    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', tick)
      inflightRef.current?.abort()
    }
  }, [refresh])

  return { status, session, error, version, serverOffsetMs, refresh }
}
