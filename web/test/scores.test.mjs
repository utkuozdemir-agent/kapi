import assert from 'node:assert/strict'
import { test } from 'node:test'

import { computeScoreRanges, scoreTone } from '../src/format.ts'

test('computeScoreRanges tracks min and max per metric across models', () => {
  const ranges = computeScoreRanges([
    { scores: { overall: 33, coding: 28, general: 25 } },
    { scores: { overall: 19, coding: 15, general: 15 } },
    { scores: { coding: 0, general: 7 } },
    {},
  ])
  assert.deepEqual(ranges.overall, { min: 19, max: 33 })
  assert.deepEqual(ranges.coding, { min: 0, max: 28 })
  assert.deepEqual(ranges.general, { min: 7, max: 25 })
})

test('scoreTone differentiates low-range scores relative to the catalog', () => {
  const aaOverall = { min: 19, max: 33 }
  assert.equal(scoreTone(33, aaOverall), 'ok')
  assert.equal(scoreTone(31, aaOverall), 'ok')
  assert.equal(scoreTone(26, aaOverall), 'info')
  assert.equal(scoreTone(24, aaOverall), 'warn')
  assert.equal(scoreTone(19, aaOverall), 'muted')

  const aaCoding = { min: 0, max: 28 }
  assert.equal(scoreTone(28, aaCoding), 'ok')
  assert.equal(scoreTone(27, aaCoding), 'ok')
  assert.equal(scoreTone(16, aaCoding), 'info')
  assert.equal(scoreTone(0, aaCoding), 'muted')
})

test('scoreTone handles high ranges, single/tied models, and omitted range fallback', () => {
  assert.equal(scoreTone(95, { min: 70, max: 95 }), 'ok')
  assert.equal(scoreTone(70, { min: 70, max: 95 }), 'muted')
  assert.equal(scoreTone(25, { min: 25, max: 25 }), 'info')

  assert.equal(scoreTone(85), 'ok')
  assert.equal(scoreTone(70), 'info')
  assert.equal(scoreTone(55), 'warn')
  assert.equal(scoreTone(30), 'muted')
})
