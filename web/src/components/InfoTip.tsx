import type { ComponentChildren } from 'preact'
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

interface InfoTipLink {
  label: string
  href: string
}

interface InfoTipProps {
  text: string
  label?: string
  link?: InfoTipLink
  trigger?: ComponentChildren
  triggerClass?: string
}

interface TipCoords {
  left: number
  top: number
  arrowLeft: number
  above: boolean
}

const CLOSE_DELAY_MS = 140

export function InfoTip({
  text,
  label = 'More information',
  link,
  trigger,
  triggerClass,
}: InfoTipProps) {
  const [open, setOpen] = useState(false)
  const [coords, setCoords] = useState<TipCoords | null>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)
  const closeTimerRef = useRef<number | null>(null)
  const interactive = Boolean(link)

  const clearCloseTimer = useCallback(() => {
    if (closeTimerRef.current !== null) {
      window.clearTimeout(closeTimerRef.current)
      closeTimerRef.current = null
    }
  }, [])

  const openNow = useCallback(() => {
    clearCloseTimer()
    setOpen(true)
  }, [clearCloseTimer])

  const scheduleClose = useCallback(() => {
    clearCloseTimer()
    if (!interactive) {
      setOpen(false)
      return
    }
    closeTimerRef.current = window.setTimeout(() => {
      closeTimerRef.current = null
      setOpen(false)
    }, CLOSE_DELAY_MS)
  }, [clearCloseTimer, interactive])

  useEffect(() => () => clearCloseTimer(), [clearCloseTimer])

  const updatePosition = useCallback(() => {
    const triggerEl = triggerRef.current
    const popupEl = popupRef.current
    if (!triggerEl || !popupEl) {
      return
    }

    const tr = triggerEl.getBoundingClientRect()
    const pr = popupEl.getBoundingClientRect()
    const margin = 10
    const gap = 8

    const triggerCenter = tr.left + tr.width / 2
    let left = triggerCenter - pr.width / 2
    if (left < margin) {
      left = margin
    } else if (left + pr.width > window.innerWidth - margin) {
      left = window.innerWidth - margin - pr.width
    }

    const above = tr.bottom + gap + pr.height > window.innerHeight - margin && tr.top > pr.height + gap + margin
    const top = above ? tr.top - gap - pr.height : tr.bottom + gap
    const arrowLeft = Math.max(12, Math.min(pr.width - 12, triggerCenter - left))

    setCoords({
      left: Math.round(left),
      top: Math.round(top),
      arrowLeft: Math.round(arrowLeft),
      above,
    })
  }, [])

  useLayoutEffect(() => {
    if (!open) {
      setCoords(null)
      return
    }
    updatePosition()
  }, [open, text, link?.href, updatePosition])

  useEffect(() => {
    if (!open) {
      return
    }

    const close = () => {
      clearCloseTimer()
      setOpen(false)
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        close()
      }
    }
    const onPointerDown = (e: MouseEvent) => {
      const target = e.target as Node
      if (!triggerRef.current?.contains(target) && !popupRef.current?.contains(target)) {
        close()
      }
    }

    window.addEventListener('scroll', close, true)
    window.addEventListener('resize', close)
    document.addEventListener('keydown', onKeyDown)
    document.addEventListener('mousedown', onPointerDown)
    return () => {
      window.removeEventListener('scroll', close, true)
      window.removeEventListener('resize', close)
      document.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('mousedown', onPointerDown)
    }
  }, [open, clearCloseTimer])

  const handleBlur = (e: FocusEvent) => {
    if (!interactive) {
      setOpen(false)
      return
    }
    const next = e.relatedTarget as Node | null
    if (next && (triggerRef.current?.contains(next) || popupRef.current?.contains(next))) {
      return
    }
    setOpen(false)
  }

  return (
    <span class="info-tip-anchor">
      <button
        ref={triggerRef}
        type="button"
        class={`${triggerClass ?? 'info-tip-btn'} ${open ? 'active' : ''}`}
        aria-label={label}
        aria-expanded={open}
        onMouseEnter={openNow}
        onMouseLeave={scheduleClose}
        onFocus={openNow}
        onBlur={handleBlur}
        onClick={(e) => {
          e.stopPropagation()
          clearCloseTimer()
          setOpen((prev) => !prev)
        }}
      >
        {trigger ?? (
          <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
            <circle cx="8" cy="8" r="6.25" />
            <path d="M8 7.25v4" stroke-linecap="round" />
            <circle cx="8" cy="4.75" r="0.65" fill="currentColor" stroke="none" />
          </svg>
        )}
      </button>
      {open && (
        <div
          ref={popupRef}
          role="tooltip"
          class={`info-tip-popup ${coords?.above ? 'above' : 'below'} ${interactive ? 'interactive' : ''}`}
          style={{
            left: coords ? `${coords.left}px` : '-9999px',
            top: coords ? `${coords.top}px` : '-9999px',
            visibility: coords ? 'visible' : 'hidden',
          }}
          onMouseEnter={interactive ? openNow : undefined}
          onMouseLeave={interactive ? scheduleClose : undefined}
          onBlur={interactive ? handleBlur : undefined}
          onClick={(e) => e.stopPropagation()}
        >
          <span
            class="info-tip-arrow"
            style={{ left: coords ? `${coords.arrowLeft}px` : '50%' }}
          />
          <div>{text}</div>
          {link && (
            <a
              class="info-tip-link"
              href={link.href}
              target="_blank"
              rel="noopener noreferrer"
              onClick={(e) => e.stopPropagation()}
            >
              {link.label}
              <svg viewBox="0 0 12 12" width="11" height="11" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M4.5 2.5h5v5" />
                <path d="M9.5 2.5L3 9" />
              </svg>
            </a>
          )}
        </div>
      )}
    </span>
  )
}
