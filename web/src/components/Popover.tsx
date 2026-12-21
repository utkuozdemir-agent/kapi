import type { ComponentChildren } from 'preact'
import { createPortal } from 'preact/compat'
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

import { computePopoverPosition } from '../viewport'

interface PopoverProps {
  open: boolean
  onClose: () => void
  align?: 'left' | 'right'
  trigger: ComponentChildren
  children: ComponentChildren
}

export function Popover({ open, onClose, align = 'right', trigger, children }: PopoverProps) {
  const anchorRef = useRef<HTMLDivElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)
  const [coords, setCoords] = useState<{ left: number; top: number } | null>(null)

  const updatePosition = useCallback(() => {
    const anchorEl = anchorRef.current
    const popupEl = popupRef.current
    if (!anchorEl || !popupEl) {
      return
    }
    const tr = anchorEl.getBoundingClientRect()
    const pr = popupEl.getBoundingClientRect()
    setCoords(
      computePopoverPosition(
        tr,
        { width: pr.width, height: pr.height },
        { width: window.innerWidth, height: window.innerHeight },
        align,
      ),
    )
  }, [align])

  useLayoutEffect(() => {
    if (!open) {
      setCoords(null)
      return
    }
    updatePosition()
  }, [open, updatePosition])

  useEffect(() => {
    if (!open) {
      return
    }

    let rafId = 0
    const scheduleReposition = () => {
      if (rafId) {
        return
      }
      rafId = window.requestAnimationFrame(() => {
        rafId = 0
        updatePosition()
      })
    }

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        onClose()
      }
    }

    const onPointerDown = (e: MouseEvent) => {
      const target = e.target as Node
      if (anchorRef.current?.contains(target) || popupRef.current?.contains(target)) {
        return
      }
      onClose()
    }

    window.addEventListener('resize', scheduleReposition)
    window.addEventListener('scroll', scheduleReposition, true)
    document.addEventListener('keydown', onKeyDown)
    document.addEventListener('mousedown', onPointerDown)
    return () => {
      if (rafId) {
        window.cancelAnimationFrame(rafId)
      }
      window.removeEventListener('resize', scheduleReposition)
      window.removeEventListener('scroll', scheduleReposition, true)
      document.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('mousedown', onPointerDown)
    }
  }, [open, onClose, updatePosition])

  return (
    <div class="popover-anchor" ref={anchorRef}>
      {trigger}
      {open &&
        createPortal(
          <div
            ref={popupRef}
            class="popover"
            role="dialog"
            style={{
              left: coords ? `${coords.left}px` : '-9999px',
              top: coords ? `${coords.top}px` : '-9999px',
              visibility: coords ? 'visible' : 'hidden',
            }}
          >
            {children}
          </div>,
          document.body,
        )}
    </div>
  )
}
