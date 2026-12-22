import assert from 'node:assert/strict'
import { test } from 'node:test'

import { formatDurationSeconds, formatElapsedMs, formatTokens } from '../src/format.ts'

test('formatDurationSeconds covers seconds through years with carry-safe rounding', () => {
  assert.equal(formatDurationSeconds(0), '0s')
  assert.equal(formatDurationSeconds(4.24), '4.2s')
  assert.equal(formatDurationSeconds(59.9), '1m')
  assert.equal(formatDurationSeconds(3599.8), '1h')
  assert.equal(formatDurationSeconds(56120), '15h 35m')
  assert.equal(formatDurationSeconds(86390), '1d')
  assert.equal(formatDurationSeconds(90000), '1d 1h')
  assert.equal(formatDurationSeconds(30 * 86400 - 10), '1mo')
  assert.equal(formatDurationSeconds(35 * 86400), '1mo 5d')
  assert.equal(formatDurationSeconds(365 * 86400), '1y')
  assert.equal(formatDurationSeconds(425 * 86400), '1y 2mo')
})

test('formatElapsedMs rolls into hours after 60 minutes', () => {
  assert.equal(formatElapsedMs(45_000), '45s')
  assert.equal(formatElapsedMs(5 * 60_000 + 3_000), '5m03s')
  assert.equal(formatElapsedMs(56120_000), '15h35m')
})

test('formatTokens switches to M before it would show 1000.0K', () => {
  assert.equal(formatTokens(999_949), '999.9K')
  assert.equal(formatTokens(999_950), '1.0M')
})
