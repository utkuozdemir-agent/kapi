import type { ComponentChildren } from 'preact'
import { useEffect, useRef } from 'preact/hooks'

interface PopoverProps {
  open: boolean
  onClose: () => void
  align?: 'left' | 'right'
  trigger: ComponentChildren
  children: ComponentChildren
}

export function Popover({ open, onClose, align = 'right', trigger, children }: PopoverProps) {
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) {
      return
    }

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        onClose()
      }
    }

    const onPointerDown = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) {
        onClose()
      }
    }

    document.addEventListener('keydown', onKeyDown)
    document.addEventListener('mousedown', onPointerDown)
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('mousedown', onPointerDown)
    }
  }, [open, onClose])

  return (
    <div class="popover-anchor" ref={ref}>
      {trigger}
      {open && (
        <div class={`popover ${align === 'left' ? 'align-left' : ''}`} role="dialog">
          {children}
        </div>
      )}
    </div>
  )
}
