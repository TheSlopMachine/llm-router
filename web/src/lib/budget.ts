// What is left of a budget, as text and as a share.
import { formatMoney } from './format'
import { tx } from './i18n.svelte'
import type { Budget } from './types'

/** "$49.50 left of $50.00", or "$2.00 over $50.00" */
export function budgetText(budget: Budget): string {
  const limit = formatMoney(budget.amount_usd)
  return budget.remaining_usd < 0
    ? tx('metrics.level.over.hint', { amount: formatMoney(-budget.remaining_usd), limit })
    : tx('metrics.level.left_of.hint', { left: formatMoney(budget.remaining_usd), limit })
}

/** the share left, 0 to 100 */
export function budgetPercent(budget: Budget): number {
  return Math.max(0, Math.min(100, (budget.remaining_usd / budget.amount_usd) * 100))
}
