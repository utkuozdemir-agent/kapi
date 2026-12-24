import type { ComponentChildren } from 'preact'
import { createPortal } from 'preact/compat'
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

import { computeTooltipPosition } from '../viewport'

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

const CLOSE_DELAY_MS = 160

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
    closeTimerRef.current = window.setTimeout(() => {
      closeTimerRef.current = null
      setOpen(false)
    }, CLOSE_DELAY_MS)
  }, [clearCloseTimer])

  useEffect(() => () => clearCloseTimer(), [clearCloseTimer])

  const updatePosition = useCallback(() => {
    const triggerEl = triggerRef.current
    const popupEl = popupRef.current
    if (!triggerEl || !popupEl) {
      return
    }

    const tr = triggerEl.getBoundingClientRect()
    const pr = popupEl.getBoundingClientRect()
    setCoords(
      computeTooltipPosition(
        tr,
        { width: pr.width, height: pr.height },
        { width: window.innerWidth, height: window.innerHeight },
      ),
    )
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
        e.preventDefault()
        close()
      }
    }
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node
      if (!triggerRef.current?.contains(target) && !popupRef.current?.contains(target)) {
        close()
      }
    }

    window.addEventListener('scroll', close, true)
    window.addEventListener('resize', close)
    document.addEventListener('keydown', onKeyDown, true)
    document.addEventListener('pointerdown', onPointerDown)
    return () => {
      window.removeEventListener('scroll', close, true)
      window.removeEventListener('resize', close)
      document.removeEventListener('keydown', onKeyDown, true)
      document.removeEventListener('pointerdown', onPointerDown)
    }
  }, [open, clearCloseTimer])

  const handleBlur = (e: FocusEvent) => {
    const next = e.relatedTarget as Node | null
    if (next && (triggerRef.current?.contains(next) || popupRef.current?.contains(next))) {
      return
    }
    scheduleClose()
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
          setOpen(true) // a tap has already opened it through focus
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
      {open &&
        createPortal(
          <div
            ref={popupRef}
            role="tooltip"
            class={`info-tip-popup ${coords?.above ? 'above' : 'below'}`}
            style={{
              left: coords ? `${coords.left}px` : '-9999px',
              top: coords ? `${coords.top}px` : '-9999px',
              visibility: coords ? 'visible' : 'hidden',
            }}
            onMouseEnter={openNow}
            onMouseLeave={scheduleClose}
            onBlur={handleBlur}
            onClick={(e) => e.stopPropagation()}
            onPointerDown={(e) => e.stopPropagation()}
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
          </div>,
          document.body,
        )}
    </span>
  )
}
