import assert from 'node:assert/strict'
import test from 'node:test'

import { applyThemeMode, normalizeThemeMode, readThemeMode } from '../src/theme.ts'

test('normalizeThemeMode accepts light and dark and defaults to system', () => {
  assert.equal(normalizeThemeMode('light'), 'light')
  assert.equal(normalizeThemeMode('dark'), 'dark')
  assert.equal(normalizeThemeMode('system'), 'system')
  assert.equal(normalizeThemeMode('sepia'), 'system')
  assert.equal(normalizeThemeMode(null), 'system')
  assert.equal(normalizeThemeMode(undefined), 'system')
})

test('applyThemeMode updates dataset, meta tag, and localStorage', () => {
  const store = new Map()
  const meta = {
    value: 'dark light',
    setAttribute(name, val) {
      if (name === 'content') {
        this.value = val
      }
    },
  }
  const dataset = {}
  const events = []
  globalThis.window = {
    localStorage: {
      getItem: (k) => (store.has(k) ? store.get(k) : null),
      setItem: (k, v) => store.set(k, v),
      removeItem: (k) => store.delete(k),
    },
    dispatchEvent: (ev) => events.push(ev.type),
  }
  globalThis.document = {
    documentElement: { dataset },
    querySelector: (sel) => (sel === 'meta[name="color-scheme"]' ? meta : null),
  }
  globalThis.CustomEvent = class {
    constructor(type) {
      this.type = type
    }
  }

  applyThemeMode('light')
  assert.equal(store.get('kapi-theme'), 'light')
  assert.equal(dataset.theme, 'light')
  assert.equal(meta.value, 'light')
  assert.equal(readThemeMode(), 'light')

  applyThemeMode('system')
  assert.equal(store.has('kapi-theme'), false)
  assert.equal('theme' in dataset, false)
  assert.equal(meta.value, 'dark light')
  assert.equal(readThemeMode(), 'system')
  assert.deepEqual(events, ['kapi-theme-change', 'kapi-theme-change'])
})
