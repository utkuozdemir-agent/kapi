export interface RectLike {
  left: number
  top: number
  right: number
  bottom: number
  width: number
  height: number
}

export interface SizeLike {
  width: number
  height: number
}

export interface ViewportLike {
  width: number
  height: number
}

export function computePopoverPosition(
  triggerRect: RectLike,
  popupSize: SizeLike,
  viewport: ViewportLike,
  align: 'left' | 'right',
  margin = 12,
  gap = 6,
): { left: number; top: number } {
  const maxLeft = Math.max(margin, viewport.width - margin - popupSize.width)
  const rawLeft = align === 'left' ? triggerRect.left : triggerRect.right - popupSize.width
  const left = Math.max(margin, Math.min(maxLeft, rawLeft))

  const fitsBelow = triggerRect.bottom + gap + popupSize.height <= viewport.height - margin
  const fitsAbove = triggerRect.top - gap - popupSize.height >= margin
  let top = triggerRect.bottom + gap
  if (!fitsBelow && fitsAbove) {
    top = triggerRect.top - gap - popupSize.height
  }
  const maxTop = Math.max(margin, viewport.height - margin - popupSize.height)
  top = Math.max(margin, Math.min(maxTop, top))

  return { left: Math.round(left), top: Math.round(top) }
}

export function computeTooltipPosition(
  triggerRect: RectLike,
  popupSize: SizeLike,
  viewport: ViewportLike,
  margin = 12,
  gap = 8,
): { left: number; top: number; arrowLeft: number; above: boolean } {
  const triggerCenter = triggerRect.left + triggerRect.width / 2
  const maxLeft = Math.max(margin, viewport.width - margin - popupSize.width)
  const left = Math.max(margin, Math.min(maxLeft, triggerCenter - popupSize.width / 2))

  const above =
    triggerRect.bottom + gap + popupSize.height > viewport.height - margin &&
    triggerRect.top > popupSize.height + gap + margin
  const rawTop = above ? triggerRect.top - gap - popupSize.height : triggerRect.bottom + gap
  const maxTop = Math.max(margin, viewport.height - margin - popupSize.height)
  const top = Math.max(margin, Math.min(maxTop, rawTop))

  const maxArrow = Math.max(12, popupSize.width - 12)
  const arrowLeft = Math.max(12, Math.min(maxArrow, triggerCenter - left))

  return {
    left: Math.round(left),
    top: Math.round(top),
    arrowLeft: Math.round(arrowLeft),
    above,
  }
}
