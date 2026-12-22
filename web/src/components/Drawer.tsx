import type { ComponentChildren } from 'preact'
import { useEffect } from 'preact/hooks'

interface DrawerProps {
  open: boolean
  title: string
  subtitle?: string
  onClose: () => void
  children: ComponentChildren
}

export function Drawer({ open, title, subtitle, onClose, children }: DrawerProps) {
  useEffect(() => {
    if (!open) {
      return
    }

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented) {
        onClose()
      }
    }

    document.addEventListener('keydown', onKeyDown)
    return () => document.removeEventListener('keydown', onKeyDown)
  }, [open, onClose])

  if (!open) {
    return null
  }

  return (
    <div
      class="drawer-backdrop"
      role="dialog"
      aria-modal="true"
      aria-label={title}
      onClick={(e) => {
        if (e.target === e.currentTarget) {
          onClose()
        }
      }}
    >
      <aside class="drawer">
        <div class="drawer-head">
          <div>
            <h2 class="drawer-title">{title}</h2>
            {subtitle && <div class="cell-sub">{subtitle}</div>}
          </div>
          <button type="button" class="btn sm" onClick={onClose} aria-label="Close drawer">
            Close
          </button>
        </div>
        <div class="drawer-body">{children}</div>
      </aside>
    </div>
  )
}
