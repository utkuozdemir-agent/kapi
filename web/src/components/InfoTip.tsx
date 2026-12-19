import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'

interface InfoTipProps {
  text: string
  label?: string
}

interface TipCoords {
  left: number
  top: number
  arrowLeft: number
  above: boolean
}

export function InfoTip({ text, label = 'More information' }: InfoTipProps) {
  const [open, setOpen] = useState(false)
  const [coords, setCoords] = useState<TipCoords | null>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const popupRef = useRef<HTMLDivElement>(null)

  const updatePosition = useCallback(() => {
    const trigger = triggerRef.current
    const popup = popupRef.current
    if (!trigger || !popup) {
      return
    }

    const tr = trigger.getBoundingClientRect()
    const pr = popup.getBoundingClientRect()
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
  }, [open, text, updatePosition])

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
  }, [open])

  return (
    <span class="info-tip-anchor">
      <button
        ref={triggerRef}
        type="button"
        class={`info-tip-btn ${open ? 'active' : ''}`}
        aria-label={label}
        aria-expanded={open}
        onMouseEnter={() => setOpen(true)}
        onMouseLeave={() => setOpen(false)}
        onFocus={() => setOpen(true)}
        onBlur={() => setOpen(false)}
        onClick={(e) => {
          e.stopPropagation()
          setOpen((prev) => !prev)
        }}
      >
        <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
          <circle cx="8" cy="8" r="6.25" />
          <path d="M8 7.25v4" stroke-linecap="round" />
          <circle cx="8" cy="4.75" r="0.65" fill="currentColor" stroke="none" />
        </svg>
      </button>
      {open && (
        <div
          ref={popupRef}
          role="tooltip"
          class={`info-tip-popup ${coords?.above ? 'above' : 'below'}`}
          style={{
            left: coords ? `${coords.left}px` : '-9999px',
            top: coords ? `${coords.top}px` : '-9999px',
            visibility: coords ? 'visible' : 'hidden',
          }}
        >
          <span
            class="info-tip-arrow"
            style={{ left: coords ? `${coords.arrowLeft}px` : '50%' }}
          />
          {text}
        </div>
      )}
    </span>
  )
}
