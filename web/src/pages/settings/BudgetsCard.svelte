<script lang="ts">
  // The spend budgets with what is left of each in its current period.
  import { Banner, Button, Card, Chip, confirmAt, DeleteButton, LevelBar, List, ListRow, remainingTint, Text, toast } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { formatMoney } from '$lib/format'
  import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
  import { createListResource } from '$lib/list-resource.svelte'
  import { openFormModal } from '$lib/modal-helpers'
  import type { Budget, Provider, Token } from '$lib/types'
  import BudgetModal from './BudgetModal.svelte'

  const PERIODS: Record<Budget['period'], TranslationKey> = {
    day: 'settings.budgets.period_day.label',
    week: 'settings.budgets.period_week.label',
    month: 'settings.budgets.period_month.label',
    year: 'settings.budgets.period_year.label',
    none: 'settings.budgets.period_none.label',
  }

  const resource = createListResource<{ budgets: Budget[]; providers: Provider[]; tokens: Token[] }>(
    async () => {
      const [budgets, providers, tokens] = await Promise.all([api.budgets.list(), api.providers.list(), api.tokens.list()])
      return { budgets, providers, tokens }
    },
    { budgets: [], providers: [], tokens: [] },
  )
  // the names of the scopes are unknown before the first load
  const ready = $derived(!resource.loading && resource.error === '')

  function scopeLabel(budget: Budget): string {
    const { providers, tokens } = resource.data
    if (budget.provider_id) {
      return tx('settings.budgets.scope_provider.label', { name: providers.find((provider) => provider.id === budget.provider_id)?.name ?? budget.provider_id })
    }
    if (budget.token_id) return tx('settings.budgets.scope_token.label', { name: tokens.find((token) => token.id === budget.token_id)?.name ?? budget.token_id })
    return t('settings.budgets.scope_all.label')
  }

  function leftText(budget: Budget): string {
    const limit = formatMoney(budget.amount_usd)
    return budget.remaining_usd < 0
      ? tx('metrics.level.over.hint', { amount: formatMoney(-budget.remaining_usd), limit })
      : tx('metrics.level.left_of.hint', { left: formatMoney(budget.remaining_usd), limit })
  }

  const percentLeft = (budget: Budget): number => Math.max(0, Math.min(100, (budget.remaining_usd / budget.amount_usd) * 100))

  function openBudget(budget: Budget | null): void {
    openFormModal(BudgetModal, {
      title: t(budget === null ? 'settings.budgets.add.title' : 'settings.budgets.edit.title'),
      props: { budget, providers: resource.data.providers, tokens: resource.data.tokens },
      onReload: () => void resource.reload(),
    })
  }

  async function remove(budget: Budget, anchor: HTMLElement): Promise<void> {
    try {
      const deleted = await confirmAt(anchor, {
        title: tx('settings.budgets.delete.title', { name: budget.name }),
        run: () => api.budgets.delete(budget.id),
      })
      if (deleted) await resource.reload()
    } catch (failure) {
      toast.error(getErrorMessage(failure))
    }
  }
</script>

{#snippet addAction()}
  <Button icon={{ name: 'add' }} text={t('settings.budgets.add.action')} disabled={!ready} onclick={() => openBudget(null)} />
{/snippet}
<Card title={t('settings.budgets.title')} footer={addAction}>
  {#if resource.error}
    <Banner tint="danger" text={resource.error} />
  {:else if resource.data.budgets.length > 0}
    <List>
      {#each resource.data.budgets as budget (budget.id)}
        <ListRow title={budget.name} subtitle={scopeLabel(budget)}>
          {#snippet accessories()}
            <Chip text={t(PERIODS[budget.period])} size="sm" tint="neutral" />
            {#if budget.measure === 'value'}<Chip text={t('metrics.cost.value.label')} size="sm" tint="neutral" />{/if}
            {#if budget.enforce}<Chip text={t('settings.budgets.enforced.label')} size="sm" tint="warning" />{/if}
          {/snippet}
          {#snippet trailing()}
            <Button buttonStyle="text" icon={{ name: 'edit' }} title={t('common.actions.edit')} ariaLabel={t('common.actions.edit')} onclick={() => openBudget(budget)} />
            <DeleteButton onclick={(event) => void remove(budget, event.currentTarget as HTMLElement)} />
          {/snippet}
          <LevelBar percent={percentLeft(budget)} tint={remainingTint(percentLeft(budget))} label={leftText(budget)} />
          <Text size="xs" foregroundStyle="secondary">{leftText(budget)}</Text>
        </ListRow>
      {/each}
    </List>
  {:else if resource.loading}
    <List loading />
  {:else}
    <Text foregroundStyle="secondary">{t('settings.budgets.empty')}</Text>
  {/if}
</Card>
