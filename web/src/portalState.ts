import { useCallback, useEffect, useRef, useState } from 'preact/hooks'

import { getMyStatus, type MemberStatus } from './portalApi'

const POLL_INTERVAL_MS = 5000

export function usePortalStatusPoller() {
  const [status, setStatus] = useState<MemberStatus | null>(null)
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
      const next = await getMyStatus(controller.signal)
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

  return { status, error, version, serverOffsetMs, refresh }
}
