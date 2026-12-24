import type { ComponentChildren } from 'preact'
import { createPortal } from 'preact/compat'
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

import { computeTooltipPosition } from '../viewport'

interface LiveHoverCardProps {
  trigger: ComponentChildren
  content: ComponentChildren
  className?: string
  triggerClass?: string
  onOpenChange?: (open: boolean) => void
}

interface CardCoords {
  left: number
  top: number
  arrowLeft: number
  above: boolean
}

const CLOSE_DELAY_MS = 160

export function LiveHoverCard({
  trigger,
  content,
  className,
  triggerClass,
  onOpenChange,
}: LiveHoverCardProps) {
  const [open, setOpen] = useState(false)
  const [coords, setCoords] = useState<CardCoords | null>(null)
  const triggerRef = useRef<HTMLSpanElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)
  const closeTimerRef = useRef<number | null>(null)
  const openingTapRef = useRef(false)
  const onOpenChangeRef = useRef(onOpenChange)
  onOpenChangeRef.current = onOpenChange

  const clearCloseTimer = useCallback(() => {
    if (closeTimerRef.current !== null) {
      window.clearTimeout(closeTimerRef.current)
      closeTimerRef.current = null
    }
  }, [])

  const applyOpen = useCallback((next: boolean) => {
    setOpen((prev) => {
      if (prev !== next) {
        onOpenChangeRef.current?.(next)
      }
      return next
    })
  }, [])

  const openNow = useCallback(() => {
    clearCloseTimer()
    applyOpen(true)
  }, [clearCloseTimer, applyOpen])

  const scheduleClose = useCallback(() => {
    clearCloseTimer()
    closeTimerRef.current = window.setTimeout(() => {
      closeTimerRef.current = null
      applyOpen(false)
    }, CLOSE_DELAY_MS)
  }, [clearCloseTimer, applyOpen])

  useEffect(() => () => clearCloseTimer(), [clearCloseTimer])

  const updatePosition = useCallback(() => {
    const trEl = triggerRef.current
    const popEl = popupRef.current
    if (!trEl || !popEl) {
      return
    }
    // the trigger itself, as its wrapper has no box with `display: contents`
    const tr = (trEl.firstElementChild ?? trEl).getBoundingClientRect()
    const pr = popEl.getBoundingClientRect()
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
  }, [open, content, updatePosition])

  useEffect(() => {
    if (!open) {
      return
    }
    const close = () => {
      clearCloseTimer()
      applyOpen(false)
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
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
    document.addEventListener('keydown', onKeyDown)
    document.addEventListener('pointerdown', onPointerDown)
    return () => {
      window.removeEventListener('scroll', close, true)
      window.removeEventListener('resize', close)
      document.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('pointerdown', onPointerDown)
    }
  }, [open, clearCloseTimer, applyOpen])

  const handleFocusOut = (e: FocusEvent) => {
    const next = e.relatedTarget as Node | null
    if (next && (triggerRef.current?.contains(next) || popupRef.current?.contains(next))) {
      return
    }
    scheduleClose()
  }

  // Without a mouse, the first tap opens the card, and only the next one reaches a link or button in the trigger.
  const handlePointerDown = (e: PointerEvent) => {
    openingTapRef.current = e.pointerType !== 'mouse' && !open
  }
  const handlePointerUp = () => {
    if (openingTapRef.current) {
      openNow()
    }
  }
  const handleClick = (e: MouseEvent) => {
    if (openingTapRef.current) {
      openingTapRef.current = false
      e.preventDefault()
      e.stopPropagation()
    }
  }

  return (
    <span
      ref={triggerRef}
      class={triggerClass ? `live-hover-anchor ${triggerClass}` : 'live-hover-anchor'}
      onMouseEnter={openNow}
      onMouseLeave={scheduleClose}
      onFocusIn={openNow}
      onFocusOut={handleFocusOut}
      onPointerDown={handlePointerDown}
      onPointerUp={handlePointerUp}
      onPointerCancel={() => {
        openingTapRef.current = false // it became a scroll
      }}
      onClickCapture={handleClick}
    >
      {trigger}
      {open &&
        createPortal(
          <div
            ref={popupRef}
            class={`info-tip-popup live-hover-card ${coords?.above ? 'above' : 'below'}${className ? ` ${className}` : ''}`}
            role="tooltip"
            style={{
              left: coords ? `${coords.left}px` : '-9999px',
              top: coords ? `${coords.top}px` : '-9999px',
              visibility: coords ? 'visible' : 'hidden',
            }}
            onMouseEnter={openNow}
            onMouseLeave={scheduleClose}
            onClick={(e) => e.stopPropagation()}
            onPointerDown={(e) => e.stopPropagation()}
          >
            {coords && (
              <span
                class="info-tip-arrow"
                style={{ left: `${coords.arrowLeft}px` }}
                aria-hidden="true"
              />
            )}
            {content}
          </div>,
          document.body,
        )}
    </span>
  )
}
