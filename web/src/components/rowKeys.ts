// rowKeys makes a clickable table row reachable with Tab and opens it with Enter or Space.
export const rowKeys = {
  tabIndex: 0,
  onKeyDown: (e: KeyboardEvent) => {
    if (e.target === e.currentTarget && (e.key === 'Enter' || e.key === ' ')) {
      e.preventDefault()
      ;(e.currentTarget as HTMLElement).click()
    }
  },
}
