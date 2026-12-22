<script lang="ts">
  // Body of the modal that adds or edits a budget. Rendered by the shared Modal shell.
  import { Banner, Field, Form, FormRow, ModalChrome, Picker, TextField, Toggle } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t, tx } from '$lib/i18n.svelte'
  import type { Budget, BudgetInput, Provider, SpendMeasure, Token } from '$lib/types'

  let { budget, token, providers, tokens, onComplete, closeModal }: {
    /** null adds a new one */
    budget: Budget | null
    /** the router token a new budget starts with */
    token?: Token
    providers: Provider[]
    tokens: Token[]
    onComplete: () => void
    closeModal: () => void
  } = $props()

  // What a budget covers is one choice in the form: everything, a provider or a router token.
  const PROVIDER = 'provider:'
  const TOKEN = 'token:'

  function scopeOf(entry: Budget | null, tokenId: string | undefined): string {
    if (entry === null) return tokenId === undefined ? '' : TOKEN + tokenId
    if (entry.provider_id) return PROVIDER + entry.provider_id
    return entry.token_id ? TOKEN + entry.token_id : ''
  }

  // the form starts from what it was opened with
  const initial = (() => budget)()
  const initialToken = (() => token)()
  let name = $state(initial?.name ?? initialToken?.name ?? '')
  let amount = $state(initial === null ? '' : String(initial.amount_usd))
  let period = $state<BudgetInput['period']>(initial?.period ?? 'month')
  let measure = $state<SpendMeasure>(initial?.measure ?? 'charge')
  let scope = $state(scopeOf(initial, initialToken?.id))
  let alerts = $state((initial?.alerts ?? [25, 10]).join(', '))
  let enforce = $state(initial?.enforce ?? false)
  let saving = $state(false)
  let error = $state('')

  const scopeOptions = $derived([
    { value: '', label: t('settings.budgets.scope_all.label') },
    ...providers.map((provider) => ({ value: PROVIDER + provider.id, label: tx('settings.budgets.scope_provider.label', { name: provider.name }) })),
    ...tokens.map((token) => ({ value: TOKEN + token.id, label: tx('settings.budgets.scope_token.label', { name: token.name }) })),
  ])
  const coversToken = $derived(scope.startsWith(TOKEN))

  const amountValue = $derived(Number(amount.replace(',', '.')))
  const amountValid = $derived(amount.trim() !== '' && Number.isFinite(amountValue) && amountValue >= 0.01)
  const alertValues = $derived(alerts.split(',').map((part) => part.trim()).filter((part) => part !== '').map(Number))
  const alertsValid = $derived(alertValues.every((alert) => Number.isInteger(alert) && alert >= 1 && alert <= 99))
  const complete = $derived(name.trim() !== '' && amountValid && alertsValid)

  async function save(): Promise<void> {
    if (!complete || saving) return
    saving = true
    error = ''
    const payload: BudgetInput = {
      name: name.trim(),
      amount_usd: amountValue,
      period,
      measure,
      provider_id: scope.startsWith(PROVIDER) ? scope.slice(PROVIDER.length) : '',
      token_id: coversToken ? scope.slice(TOKEN.length) : '',
      alerts: alertValues,
      enforce: coversToken && enforce,
    }
    try {
      if (initial === null) await api.budgets.create(payload)
      else await api.budgets.update(initial.id, payload)
      onComplete()
    } catch (failure) {
      error = getErrorMessage(failure)
    } finally {
      saving = false
    }
  }
</script>

<ModalChrome buttons={[
  { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: saving },
  {
    label: saving ? t('common.actions.saving') : t(initial === null ? 'common.actions.add' : 'common.actions.save'),
    buttonStyle: 'prominent', onclick: () => void save(), disabled: saving || !complete,
  },
]} />

{#if error}
  <Banner tint="danger" text={error} />
{/if}
<Form>
  <FormRow>
    <Field label={t('common.labels.name')}>
      <TextField bind:value={name} autocomplete="off" />
    </Field>
    <Field label={t('settings.budgets.amount.label')} error={amount !== '' && !amountValid ? t('settings.budgets.amount.error') : ''}>
      <TextField bind:value={amount} inputmode="decimal" placeholder="100" autocomplete="off" />
    </Field>
  </FormRow>
  <Field label={t('settings.budgets.scope.label')}>
    <Picker bind:value={scope} options={scopeOptions} ariaLabel={t('settings.budgets.scope.label')} />
  </Field>
  <FormRow>
    <Field label={t('settings.budgets.period.label')}>
      <Picker
        value={period}
        options={[
          { value: 'day', label: t('settings.budgets.period_day.label') },
          { value: 'week', label: t('settings.budgets.period_week.label') },
          { value: 'month', label: t('settings.budgets.period_month.label') },
          { value: 'year', label: t('settings.budgets.period_year.label') },
          { value: 'none', label: t('settings.budgets.period_none.label') },
        ]}
        ariaLabel={t('settings.budgets.period.label')}
        onchange={(next) => (period = next as BudgetInput['period'])}
      />
    </Field>
    <Field label={t('metrics.cost.measure.label')}>
      <Picker
        value={measure}
        options={[{ value: 'charge', label: t('metrics.cost.charge.label') }, { value: 'value', label: t('metrics.cost.value.label') }]}
        ariaLabel={t('metrics.cost.measure.label')}
        onchange={(next) => (measure = next as SpendMeasure)}
      />
    </Field>
  </FormRow>
  <Field
    label={t('settings.budgets.alerts.label')}
    hint={t('settings.budgets.alerts.hint')}
    error={alertsValid ? '' : t('settings.budgets.alerts.error')}
  >
    <TextField bind:value={alerts} placeholder="25, 10" autocomplete="off" />
  </Field>
  {#if coversToken}
    <Field orientation="horizontal" label={t('settings.budgets.enforce.label')} description={t('settings.budgets.enforce.hint')}>
      <Toggle bind:checked={enforce} ariaLabel={t('settings.budgets.enforce.label')} />
    </Field>
  {/if}
</Form>
