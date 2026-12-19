export interface ToastItem {
  id: number
  kind: 'ok' | 'info' | 'err'
  message: string
}

interface ToastStackProps {
  items: ToastItem[]
  onDismiss: (id: number) => void
}

export function ToastStack({ items, onDismiss }: ToastStackProps) {
  if (items.length === 0) {
    return null
  }

  return (
    <div class="toast-stack" role="status" aria-live="polite">
      {items.map((item) => (
        <div key={item.id} class={`toast ${item.kind}`}>
          <span>{item.message}</span>
          <button
            type="button"
            class="toast-close"
            aria-label="Dismiss notification"
            onClick={() => onDismiss(item.id)}
          >
            x
          </button>
        </div>
      ))}
    </div>
  )
}
