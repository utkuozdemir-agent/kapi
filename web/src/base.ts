/// <reference types="vite/client" />

// Empty in the kapi binary. The demo on GitHub Pages is served from a subdirectory.
export const basePath = (import.meta.env?.BASE_URL ?? '/').replace(/\/$/, '')

export function appURL(path: string): string {
  return basePath + path
}

export function currentPath(): string {
  return window.location.pathname.slice(basePath.length) || '/'
}
