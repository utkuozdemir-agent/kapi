import { useThemeMode, type ThemeMode } from '../theme'

const OPTIONS: { mode: ThemeMode; label: string }[] = [
  { mode: 'system', label: 'System theme' },
  { mode: 'light', label: 'Light theme' },
  { mode: 'dark', label: 'Dark theme' },
]

function ThemeIcon({ mode }: { mode: ThemeMode }) {
  if (mode === 'light') {
    return (
      <svg viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <circle cx="8" cy="8" r="3" />
        <path d="M8 1.5v1.6M8 12.9v1.6M1.5 8h1.6M12.9 8h1.6M3.4 3.4l1.1 1.1M11.5 11.5l1.1 1.1M12.6 3.4l-1.1 1.1M4.5 11.5l-1.1 1.1" />
      </svg>
    )
  }
  if (mode === 'dark') {
    return (
      <svg viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="M13.2 10.1A5.5 5.5 0 1 1 5.9 2.8a4.3 4.3 0 0 0 7.3 7.3z" />
      </svg>
    )
  }
  return (
    <svg viewBox="0 0 16 16" width="13" height="13" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <rect x="2" y="2.5" width="12" height="8.5" rx="1.5" />
      <path d="M5.5 13.5h5M8 11v2.5" />
    </svg>
  )
}

export function ThemeToggle() {
  const [mode, setMode] = useThemeMode()

  return (
    <div class="theme-toggle" role="group" aria-label="Color theme">
      {OPTIONS.map((opt) => {
        const active = mode === opt.mode
        return (
          <button
            key={opt.mode}
            type="button"
            class={`theme-toggle-btn ${active ? 'active' : ''}`}
            aria-pressed={active}
            aria-label={opt.label}
            title={opt.label}
            onClick={() => setMode(opt.mode)}
          >
            <ThemeIcon mode={opt.mode} />
          </button>
        )
      })}
    </div>
  )
}
