export interface BudgetLike {
  enforced: boolean
  exhausted: boolean
  utilization: number
  available_at?: string
  label: string
}

export function budgetTone(b: BudgetLike): 'ok' | 'warn' | 'fail' {
  if (b.exhausted) {
    return 'fail'
  }
  if (b.utilization >= 0.7) {
    return 'warn'
  }
  return 'ok'
}

export function budgetPercentValue(b: BudgetLike): number {
  const raw = Math.max(0, b.utilization * 100)
  if (raw >= 99 && raw < 100) {
    return 99
  }
  return Math.min(100, raw)
}

export function budgetPercentLabel(b: BudgetLike): string {
  if (b.utilization >= 1) {
    return `${Math.round(b.utilization * 100)}%`
  }
  const pct = budgetPercentValue(b)
  return `${pct.toFixed(pct > 0 && pct < 10 ? 1 : 0)}%`
}

export function exhaustedBudgetSummary(budgets?: BudgetLike[]): BudgetLike | null {
  if (!budgets || budgets.length === 0) {
    return null
  }
  let blocking: BudgetLike | null = null
  let latestAvail = -1
  for (const b of budgets) {
    if (!b.exhausted) {
      continue
    }
    const avail = b.available_at ? Date.parse(b.available_at) : 0
    if (!blocking || avail > latestAvail) {
      blocking = b
      latestAvail = avail
    }
  }
  return blocking
}
