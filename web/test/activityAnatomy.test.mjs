import assert from 'node:assert/strict'
import { test } from 'node:test'

import { computeAnatomySegments } from '../src/activityAnatomy.ts'

test('queue wait is its own segment and tail never absorbs it', () => {
  const segs = computeAnatomySegments(5000, 1200, 3000, 800)
  assert.deepEqual(segs.map((s) => [s.key, s.ms]), [['queued', 800], ['ttft', 1200], ['decode', 3000], ['tail', 0]])
  assert.equal(segs.reduce((sum, s) => sum + s.ms, 0), 5000)
})

test('no queue wait keeps the previous TTFT/decode/tail split', () => {
  const segs = computeAnatomySegments(1000, 200, 600, 0)
  assert.deepEqual(segs.map((s) => [s.key, s.ms]), [['queued', 0], ['ttft', 200], ['decode', 600], ['tail', 200]])
})

test('oversized inputs clamp against the remaining total', () => {
  const segs = computeAnatomySegments(1000, 900, 900, 900)
  assert.deepEqual(segs.map((s) => [s.key, s.ms]), [['queued', 900], ['ttft', 100], ['decode', 0], ['tail', 0]])
  assert.deepEqual(computeAnatomySegments(0, 100, 100, 100), [])
})
