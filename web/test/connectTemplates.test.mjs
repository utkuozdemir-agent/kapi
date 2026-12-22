import assert from 'node:assert/strict'
import test from 'node:test'

import {
  buildClaudeCodeSettings,
  buildClaudeCodeShell,
  buildCodexConfig,
  buildOpenCodeConfig,
  buildQuickTestCommands,
  defaultChatModelId,
  defaultOpenCodeModelIds,
  deriveAnthropicBaseURL,
  eligibleChatModels,
  formatContextWindow,
  makeConnectTarget,
  nonChatEndpointRows,
  reconcileSelectedIds,
} from '../src/connectTemplates.ts'

const ORIGIN = 'https://portal.example.com'
const TRUSTED = makeConnectTarget(`${ORIGIN}/v1`, 'trusted')
const API_KEY = makeConnectTarget('https://api.example.com/v1/', 'api_key')

test('deriveAnthropicBaseURL strips /v1 and /openai/v1 suffixes', () => {
  assert.equal(deriveAnthropicBaseURL('https://portal.example.com/v1'), 'https://portal.example.com')
  assert.equal(deriveAnthropicBaseURL('https://portal.example.com/v1/'), 'https://portal.example.com')
  assert.equal(deriveAnthropicBaseURL('https://portal.example.com/openai/v1'), 'https://portal.example.com')
  assert.equal(deriveAnthropicBaseURL('https://portal.example.com'), 'https://portal.example.com')
})

test('formatContextWindow formats token counts cleanly', () => {
  assert.equal(formatContextWindow(undefined), undefined)
  assert.equal(formatContextWindow(0), undefined)
  assert.equal(formatContextWindow(131072), '128k ctx')
  assert.equal(formatContextWindow(262144), '256k ctx')
  assert.equal(formatContextWindow(1048576), '1M ctx')
})

test('empty catalog yields empty chat defaults and no chat curl command', () => {
  assert.deepEqual(eligibleChatModels([]), [])
  assert.equal(defaultChatModelId([]), '')
  assert.deepEqual(defaultOpenCodeModelIds([]), [])
  const cmds = buildQuickTestCommands(TRUSTED, '')
  assert.equal(cmds.statusCmd, "curl -fsS 'https://portal.example.com/v1/kapi/status'")
  assert.equal(cmds.modelsCmd, "curl -fsS 'https://portal.example.com/v1/models'")
  assert.equal(cmds.chatCmd, undefined)
})

test('audio-only catalog never selects whisper for coding clients', () => {
  const models = [
    { id: 'whisper-large-v3', kind: 'audio', tags: ['stt'] },
    { id: 'flux-model', kind: 'image' },
  ]
  assert.deepEqual(eligibleChatModels(models), [])
  assert.equal(defaultChatModelId(models), '')
  assert.deepEqual(defaultOpenCodeModelIds(models), [])
})

test('ocr-only chat catalog still falls back to ocr chat models', () => {
  const models = [{ id: 'ocr-vl', kind: 'chat', tags: ['OCR', 'vision'] }]
  assert.equal(defaultChatModelId(models), 'ocr-vl')
  assert.deepEqual(defaultOpenCodeModelIds(models), ['ocr-vl'])
})

test('mixed catalog sorts coding score ahead of overall and unchecks ocr by default', () => {
  const models = [
    { id: 'ocr-vl', kind: 'chat', tags: ['ocr'], scores: { overall: 99, coding: 99 } },
    { id: 'general-chat', kind: 'chat', scores: { overall: 90, coding: 70 } },
    { id: 'coder-chat', kind: 'chat', scores: { overall: 82, coding: 88 } },
    { id: 'embed-small', kind: 'embedding' },
  ]
  const sorted = eligibleChatModels(models)
  assert.deepEqual(
    sorted.map((m) => m.id),
    ['coder-chat', 'general-chat', 'ocr-vl'],
  )
  assert.equal(defaultChatModelId(models), 'coder-chat')
  assert.deepEqual(defaultOpenCodeModelIds(models), ['coder-chat', 'general-chat'])
})

test('reconcileSelectedIds preserves user choices and drops revoked models', () => {
  const initial = [
    { id: 'a', kind: 'chat' },
    { id: 'b', kind: 'chat' },
    { id: 'c', kind: 'chat', tags: ['ocr'] },
  ]
  assert.deepEqual(reconcileSelectedIds(null, initial), ['a', 'b'])

  const afterPoll = [
    { id: 'b', kind: 'chat' },
    { id: 'c', kind: 'chat', tags: ['ocr'] },
    { id: 'd', kind: 'chat' },
  ]
  assert.deepEqual(reconcileSelectedIds(['b', 'a'], afterPoll), ['b'])
})

test('OpenCode v2 emits capabilities and limit when metadata is present and omits them when absent', () => {
  const rich = {
    id: 'qwen-coder-32b',
    kind: 'chat',
    context_window: 262144,
    max_output_tokens: 32768,
    capabilities: { tools: true, reasoning: true, vision: true },
  }
  const bare = { id: 'plain-chat', kind: 'chat' }
  const parsed = JSON.parse(buildOpenCodeConfig(TRUSTED, [rich, bare], 'full'))
  assert.deepEqual(parsed.providers.kapi.models['qwen-coder-32b'], {
    name: 'qwen-coder-32b',
    capabilities: {
      tools: true,
      reasoning: { supported: true },
      input: ['text', 'image'],
    },
    limit: {
      context: 262144,
      output: 32768,
    },
  })
  assert.deepEqual(parsed.providers.kapi.models['plain-chat'], { name: 'plain-chat' })
})

test('special-character model IDs serialize cleanly in trusted mode', () => {
  const nastyId = `org/model:q4 "quoted" 'single' \\slash`
  const models = [{ id: nastyId, kind: 'chat' }]

  const fullRaw = buildOpenCodeConfig(TRUSTED, models, 'full')
  const full = JSON.parse(fullRaw)
  assert.equal(full.$schema, 'https://opencode.ai/config.json')
  assert.equal(full.providers.kapi.package, '@opencode/ai/providers/openai-compatible')
  assert.equal(full.providers.kapi.settings.baseURL, `${ORIGIN}/v1`)
  assert.equal(full.providers.kapi.settings.apiKey, 'kapi')
  assert.equal(full.providers.kapi.models[nastyId].name, nastyId)

  const mergeRaw = buildOpenCodeConfig(TRUSTED, models, 'merge')
  const merge = JSON.parse(`{\n${mergeRaw}\n}`)
  assert.equal(merge.kapi.models[nastyId].name, nastyId)

  const claudeSettings = JSON.parse(buildClaudeCodeSettings(TRUSTED, { id: nastyId }))
  assert.equal(claudeSettings.env.ANTHROPIC_BASE_URL, ORIGIN)
  assert.ok(!claudeSettings.env.ANTHROPIC_BASE_URL.endsWith('/v1'))
  assert.equal(claudeSettings.env.ANTHROPIC_AUTH_TOKEN, 'kapi')
  assert.equal(claudeSettings.env.ANTHROPIC_API_KEY, '')
  assert.equal(claudeSettings.env.ANTHROPIC_MODEL, nastyId)
  assert.equal(claudeSettings.env.ANTHROPIC_DEFAULT_HAIKU_MODEL, nastyId)
  assert.equal(claudeSettings.env.ANTHROPIC_DEFAULT_SONNET_MODEL, nastyId)
  assert.equal(claudeSettings.env.ANTHROPIC_DEFAULT_OPUS_MODEL, nastyId)
  assert.equal(claudeSettings.env.CLAUDE_CODE_SUBAGENT_MODEL, nastyId)

  const claudeShell = buildClaudeCodeShell(TRUSTED, { id: nastyId })
  assert.ok(claudeShell.includes(`ANTHROPIC_BASE_URL='${ORIGIN}'`))
  assert.ok(claudeShell.includes('unset ANTHROPIC_API_KEY'))
  assert.ok(claudeShell.includes(`'\\''single'\\''`))

  const codex = buildCodexConfig(TRUSTED, { id: nastyId })
  assert.equal(codex.topOfFile, `model_provider = "kapi"\nmodel = ${JSON.stringify(nastyId)}`)
  assert.equal(
    codex.providerTable,
    `[model_providers.kapi]\nname = "kapi"\nbase_url = "${ORIGIN}/v1"\nwire_api = "responses"`,
  )
  assert.equal(codex.envHint, undefined)

  const cmds = buildQuickTestCommands(TRUSTED, nastyId)
  assert.ok(cmds.chatCmd?.includes(`/v1/chat/completions`))
  assert.ok(cmds.chatCmd?.includes(`'\\''single'\\''`))
  assert.ok(!cmds.statusCmd.includes('Authorization:'))
})

test('api_key mode emits YOUR_API_KEY, Codex env_key, and curl Authorization headers', () => {
  const models = [{ id: 'coder', kind: 'chat' }]
  const openCode = JSON.parse(buildOpenCodeConfig(API_KEY, models, 'full'))
  assert.equal(openCode.providers.kapi.settings.baseURL, 'https://api.example.com/v1')
  assert.equal(openCode.providers.kapi.settings.apiKey, 'YOUR_API_KEY')

  const claude = JSON.parse(buildClaudeCodeSettings(API_KEY, { id: 'coder' }))
  assert.equal(claude.env.ANTHROPIC_BASE_URL, 'https://api.example.com')
  assert.equal(claude.env.ANTHROPIC_AUTH_TOKEN, 'YOUR_API_KEY')

  const codex = buildCodexConfig(API_KEY, { id: 'coder' })
  assert.ok(codex.providerTable.includes('env_key = "KAPI_API_KEY"'))
  assert.equal(codex.envHint, "export KAPI_API_KEY='YOUR_API_KEY'")

  const cmds = buildQuickTestCommands(API_KEY, 'coder')
  assert.ok(cmds.statusCmd.includes("-H 'Authorization: Bearer YOUR_API_KEY'"))
  assert.ok(cmds.modelsCmd.includes("-H 'Authorization: Bearer YOUR_API_KEY'"))
  assert.ok(cmds.chatCmd?.includes("-H 'Authorization: Bearer YOUR_API_KEY'"))
})

test('Claude Code and Codex get the limits of the model, and nothing when they are unknown', () => {
  const model = { id: 'coder', kind: 'chat', context_window: 131072, max_output_tokens: 32768 }
  const env = JSON.parse(buildClaudeCodeSettings(TRUSTED, model)).env
  assert.equal(env.CLAUDE_CODE_MAX_CONTEXT_TOKENS, '131072')
  assert.equal(env.CLAUDE_CODE_MAX_OUTPUT_TOKENS, '32768')
  const shell = buildClaudeCodeShell(TRUSTED, model)
  assert.ok(shell.includes('\nCLAUDE_CODE_MAX_CONTEXT_TOKENS=131072 \\\nCLAUDE_CODE_MAX_OUTPUT_TOKENS=32768 \\\n'))
  assert.ok(buildCodexConfig(TRUSTED, model).topOfFile.endsWith('\nmodel_context_window = 131072'))

  const bare = { id: 'coder', kind: 'chat' }
  assert.ok(!buildClaudeCodeSettings(TRUSTED, bare).includes('CLAUDE_CODE_MAX_'))
  assert.ok(!buildClaudeCodeShell(TRUSTED, bare).includes('CLAUDE_CODE_MAX_'))
  assert.ok(!buildCodexConfig(TRUSTED, bare).topOfFile.includes('model_context_window'))
})

test('nonChatEndpointRows groups non-chat workloads in display order', () => {
  const models = [
    { id: 'chat-1', kind: 'chat' },
    { id: 'dec-1', kind: 'decision' },
    { id: 'img-2', kind: 'image' },
    { id: 'img-1', kind: 'image' },
    { id: 'emb-1', kind: 'embedding' },
    { id: 'aud-1', kind: 'audio' },
    { id: 'rr-1', kind: 'rerank' },
  ]
  const rows = nonChatEndpointRows(models)
  assert.deepEqual(
    rows.map((r) => [r.kind, r.models]),
    [
      ['embedding', ['emb-1']],
      ['image', ['img-1', 'img-2']],
      ['audio', ['aud-1']],
      ['rerank', ['rr-1']],
      ['decision', ['dec-1']],
    ],
  )
})
