import assert from 'node:assert/strict'
import { test } from 'node:test'

import { budgetPercentLabel, budgetPercentValue, budgetTone, exhaustedBudgetSummary } from '../src/budgets.ts'

const budget = (utilization, enforced = true) => ({
  label: 'Session',
  enforced,
  exhausted: enforced && utilization >= 1,
  utilization,
})

test('the percentage reaches 100 only when the budget is used up', () => {
  assert.equal(budgetPercentLabel(budget(0)), '0%')
  assert.equal(budgetPercentLabel(budget(0.052)), '5.2%')
  assert.equal(budgetPercentLabel(budget(0.996)), '99%')
  assert.equal(budgetPercentLabel(budget(1)), '100%')
  assert.equal(budgetPercentLabel(budget(1.22, false)), '122%')
  assert.equal(budgetPercentValue(budget(1.22, false)), 100)
})

test('only a budget which blocks requests is red', () => {
  assert.equal(budgetTone(budget(0.5)), 'ok')
  assert.equal(budgetTone(budget(0.7)), 'warn')
  assert.equal(budgetTone(budget(1)), 'fail')
  assert.equal(budgetTone(budget(1.22, false)), 'warn')
  assert.equal(exhaustedBudgetSummary([budget(1.22, false)]), null)
  assert.equal(exhaustedBudgetSummary([budget(1.22, false), budget(1)])?.enforced, true)
})
