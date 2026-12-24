const KEY_PREFIX = 'kapi-usual-model'

function storageKey(userId: string): string {
  return `${KEY_PREFIX}:${userId || 'admin'}`
}

// usualModelFor returns the model the user picked last in Connect, or '' when
// nothing is stored or storage is unavailable (private browsing, WASM demo
// without a DOM storage backend).
export function usualModelFor(userId: string, available: string[]): string {
  try {
    const stored = window.localStorage.getItem(storageKey(userId))
    return stored && available.includes(stored) ? stored : ''
  } catch {
    return ''
  }
}

export function rememberUsualModel(userId: string, modelId: string): void {
  try {
    if (modelId) {
      window.localStorage.setItem(storageKey(userId), modelId)
    } else {
      window.localStorage.removeItem(storageKey(userId))
    }
  } catch {
    // Ignore storage errors (private browsing, quota limits).
  }
}
