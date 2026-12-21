import assert from 'node:assert/strict'
import test from 'node:test'

import { buildPreviewURL, buildURL, normalizeHash, parsePreviewParams, patchURL } from '../src/urlState.ts'

test('normalizeHash adds leading hash and drops empty values', () => {
  assert.equal(normalizeHash(''), '')
  assert.equal(normalizeHash('#'), '')
  assert.equal(normalizeHash('models'), '#models')
  assert.equal(normalizeHash('#upstreams'), '#upstreams')
})

test('buildURL skips empty params and appends hash', () => {
  assert.equal(buildURL('/settings', { upstream: 'mac_a', empty: '', skip: null, undef: undefined }), '/settings?upstream=mac_a')
  assert.equal(buildURL('/', { upstream: 'mac_a' }, 'models'), '/?upstream=mac_a#models')
  assert.equal(buildURL('/models'), '/models')
})

test('patchURL updates, deletes, preserves unrelated params and hash', () => {
  assert.equal(
    patchURL('/users', '?filter=paused&q=ali', { user: 'alice' }),
    '/users?filter=paused&q=ali&user=alice',
  )
  assert.equal(
    patchURL('/users', '?filter=paused&user=alice', { user: null, filter: '' }, 'users'),
    '/users#users',
  )
})

test('parsePreviewParams and buildPreviewURL round-trip preview routes', () => {
  assert.deepEqual(parsePreviewParams(''), { previewUser: null, previewTo: '/' })
  assert.deepEqual(parsePreviewParams('?preview=alice'), { previewUser: 'alice', previewTo: '/' })

  const encoded = buildPreviewURL('alice', '/activity?user=alice')
  assert.equal(encoded, '/?preview=alice&preview_to=%2Factivity%3Fuser%3Dalice')
  assert.deepEqual(parsePreviewParams(encoded.slice(1)), {
    previewUser: 'alice',
    previewTo: '/activity?user=alice',
  })

  // Non-relative preview_to falls back to '/'.
  assert.deepEqual(parsePreviewParams('?preview=alice&preview_to=https://evil.example'), {
    previewUser: 'alice',
    previewTo: '/',
  })
})
