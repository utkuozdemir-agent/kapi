export function isPortalScope(): boolean {
  const meta = document.querySelector('meta[name="kapi-scope"]')
  return meta?.getAttribute('content') === 'portal'
}
