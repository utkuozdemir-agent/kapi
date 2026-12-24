import assert from 'node:assert/strict'
import { test } from 'node:test'

import { rememberUsualModel, usualModelFor } from '../src/usualModel.ts'

const store = new Map()
globalThis.window = {
  localStorage: {
    getItem: (k) => store.get(k) ?? null,
    setItem: (k, v) => store.set(k, v),
    removeItem: (k) => store.delete(k),
  },
}

test('usual model is remembered per user and validated against availability', () => {
  rememberUsualModel('bob', 'qwen4')
  assert.equal(usualModelFor('bob', ['qwen4', 'nemochonk']), 'qwen4')
  assert.equal(usualModelFor('alice', ['qwen4']), '')
  assert.equal(usualModelFor('bob', ['nemochonk']), '')
})

test('empty model ids clear a remembered preference', () => {
  rememberUsualModel('carol', 'qwen4')
  assert.equal(usualModelFor('carol', ['qwen4']), 'qwen4')
  rememberUsualModel('carol', '')
  assert.equal(usualModelFor('carol', ['qwen4']), '')
})
