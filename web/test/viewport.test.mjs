import assert from 'node:assert/strict'
import { test } from 'node:test'

import { computePopoverPosition, computeTooltipPosition } from '../src/viewport.ts'

test('computePopoverPosition clamps mobile Maintenance popover inside viewport', () => {
  const pos = computePopoverPosition(
    { left: 115, top: 96, right: 205, bottom: 128, width: 90, height: 32 },
    { width: 280, height: 180 },
    { width: 390, height: 844 },
    'right',
  )
  assert.equal(pos.left, 12)
  assert.equal(pos.top, 134)
})

test('computePopoverPosition flips above when near bottom edge', () => {
  const pos = computePopoverPosition(
    { left: 300, top: 760, right: 380, bottom: 792, width: 80, height: 32 },
    { width: 220, height: 140 },
    { width: 390, height: 844 },
    'left',
  )
  assert.equal(pos.left, 158)
  assert.equal(pos.top, 614)
})

test('computeTooltipPosition clamps near left and right edges and keeps arrow inside popup', () => {
  const leftPos = computeTooltipPosition(
    { left: 6, top: 100, right: 24, bottom: 118, width: 18, height: 18 },
    { width: 260, height: 80 },
    { width: 390, height: 844 },
  )
  assert.equal(leftPos.left, 12)
  assert.equal(leftPos.arrowLeft, 12)
  assert.equal(leftPos.above, false)

  const rightPos = computeTooltipPosition(
    { left: 368, top: 100, right: 386, bottom: 118, width: 18, height: 18 },
    { width: 260, height: 80 },
    { width: 390, height: 844 },
  )
  assert.equal(rightPos.left, 118)
  assert.equal(rightPos.arrowLeft, 248)
})
