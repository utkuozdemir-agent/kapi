// Browsers show the title of an element only to a mouse. This shows it after a tap, too.

import { computeTooltipPosition } from './viewport'

// A tap on these does something already.
const interactive = 'a[href], button, input, select, textarea, label, summary, .clickable, .live-hover-anchor'

export function showTitlesOnTap() {
  let popup: HTMLElement | null = null
  const hide = () => {
    popup?.remove()
    popup = null
  }

  document.addEventListener('pointerdown', hide)
  window.addEventListener('scroll', hide, true)
  window.addEventListener('resize', hide)
  window.addEventListener('popstate', hide)
  document.addEventListener('pointerup', (e) => {
    const target = e.target
    if (e.pointerType === 'mouse' || !(target instanceof Element) || target.closest(interactive)) {
      return
    }
    const owner = target.closest('[title]')
    const text = owner?.getAttribute('title')
    if (owner && text) {
      hide()
      popup = show(owner, text)
    }
  })
}

function show(owner: Element, text: string): HTMLElement {
  const popup = document.createElement('div')
  popup.className = 'info-tip-popup'
  popup.setAttribute('role', 'tooltip')
  popup.textContent = text
  const arrow = document.createElement('span')
  arrow.className = 'info-tip-arrow'
  popup.append(arrow)
  document.body.append(popup)

  const pos = computeTooltipPosition(owner.getBoundingClientRect(), popup.getBoundingClientRect(), {
    width: window.innerWidth,
    height: window.innerHeight,
  })
  popup.classList.add(pos.above ? 'above' : 'below')
  popup.style.left = `${pos.left}px`
  popup.style.top = `${pos.top}px`
  arrow.style.left = `${pos.arrowLeft}px`
  return popup
}
