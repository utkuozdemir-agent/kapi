import type { ComponentChildren } from 'preact'
import { createPortal } from 'preact/compat'
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

import { computeTooltipPosition } from '../viewport'

interface LiveHoverCardProps {
  trigger: ComponentChildren
  content: ComponentChildren
  className?: string
  triggerClass?: string
}

interface CardCoords {
  left: number
  top: number
  arrowLeft: number
  above: boolean
}

export function LiveHoverCard({ trigger, content, className, triggerClass }: LiveHoverCardProps) {
  const [open, setOpen] = useState(false)
  const [coords, setCoords] = useState<CardCoords | null>(null)
  const triggerRef = useRef<HTMLSpanElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)

  const updatePosition = useCallback(() => {
    const trEl = triggerRef.current
    const popEl = popupRef.current
    if (!trEl || !popEl) {
      return
    }
    const tr = trEl.getBoundingClientRect()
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
    const close = () => setOpen(false)
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        close()
      }
    }
    window.addEventListener('scroll', close, true)
    window.addEventListener('resize', close)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      window.removeEventListener('scroll', close, true)
      window.removeEventListener('resize', close)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [open])

  return (
    <span
      ref={triggerRef}
      class={triggerClass ? `live-hover-anchor ${triggerClass}` : 'live-hover-anchor'}
      onMouseEnter={() => setOpen(true)}
      onMouseLeave={() => setOpen(false)}
      onFocusIn={() => setOpen(true)}
      onFocusOut={() => setOpen(false)}
    >
      {trigger}
      {open &&
        createPortal(
          <div
            ref={popupRef}
            class={`info-tip-popup live-hover-card${coords?.above ? ' above' : ''}${className ? ` ${className}` : ''}`}
            role="tooltip"
            style={{
              left: coords ? `${coords.left}px` : '-9999px',
              top: coords ? `${coords.top}px` : '-9999px',
              visibility: coords ? 'visible' : 'hidden',
              pointerEvents: 'none',
            }}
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
