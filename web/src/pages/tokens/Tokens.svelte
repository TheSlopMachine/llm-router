<script lang="ts">
  import { Button, CodeBlock, DeleteButton, FloatingView, HStack, LevelBar, remainingTint, SearchField, Section, Table, Text, TextField, VStack, Banner, Header, RelativeTime, confirmAt, type TableColumn, ContentUnavailable, modal } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { filterByFields } from '$lib/filter'
  import { createListResource } from '$lib/list-resource.svelte'
  import { resolveTokenScopeLabel } from '$lib/token-scope'
  import TokenSuccessView from './components/TokenSuccessView.svelte'
  import TokenWizard from './components/TokenWizard.svelte'
  import BudgetModal from '../../components/domain/BudgetModal.svelte'
  import { budgetPercent, budgetText } from '$lib/budget'
  import { openFormModal } from '$lib/modal-helpers'
  import type { Budget, Token, Provider, TokenUsageInfo, CredentialScope } from '$lib/types'
  import { n, t, tx } from '$lib/i18n.svelte'

  const tokenColumns: TableColumn[] = [
    { key: 'name', title: t('common.labels.name'), width: '1fr', minWidth: 'var(--fui-table-col-xl)', priority: 1 },
    { key: 'created', title: t('common.actions.created'), width: 'var(--fui-table-col-xl)', minWidth: 'var(--fui-table-col-lg)', priority: 3 },
    { key: 'used', title: t('credentials.last_used'), width: '1fr', minWidth: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'budget', title: t('tokens.budget.title'), width: '1fr', minWidth: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'actions', title: t('common.labels.actions'), width: 'var(--fui-table-col-2xl)', minWidth: 'var(--fui-table-col-2xl)', align: 'right', priority: 1 },
  ]

  const resource = createListResource<{ tokens: Token[]; providers: Provider[]; tokenUsage: Record<string, TokenUsageInfo>; budgets: Budget[] }>(
    async () => {
      const [t, p, u, budgets] = await Promise.all([api.tokens.list(), api.providers.list(), api.tokens.usage(), api.budgets.list()])
      return { tokens: t || [], providers: p || [], tokenUsage: u || {}, budgets }
    },
    { tokens: [], providers: [], tokenUsage: {}, budgets: [] }
  )

  /** the budget of a token with the least left; Settings lists all of them */
  function budgetOf(token: Token): Budget | null {
    return resource.data.budgets.filter((budget) => budget.token_id === token.id).sort((a, b) => budgetPercent(a) - budgetPercent(b))[0] ?? null
  }

  function openBudget(token: Token): void {
    const budget = budgetOf(token)
    openFormModal(BudgetModal, {
      title: t(budget === null ? 'settings.budgets.add.title' : 'settings.budgets.edit.title'),
      props: { budget, token, providers: resource.data.providers, tokens: resource.data.tokens },
      onReload: () => void resource.reload(),
    })
  }

  let newTokenSecret = $state<string | null>(null)
  let query = $state('')
  const visibleTokens = $derived(filterByFields(resource.data.tokens, query, (token) => [token.name]))

  function openWizard(mode: 'create' | 'edit', token?: Token): void {
    resource.error = ''
    const title = mode === 'edit' ? t('tokens.edit.title') : t('tokens.actions.new')
    modal.open({
      title,
      content: TokenWizard,
      severity: 'medium',
      size: 'lg',
      props: {
        providers: resource.data.providers,
        editingToken: mode === 'edit' ? (token ?? null) : null,
        onComplete: async () => {
          await resource.reload()
        }
      }
    })
  }

  function openCreate(): void { openWizard('create') }
  function openEdit(token: Token): void { openWizard('edit', token) }

  let cloneSource = $state<Token | null>(null)
  let cloneAnchor = $state<HTMLElement>()
  let cloneName = $state('')
  let cloneSaving = $state(false)
  let cloneError = $state('')

  function openClone(token: Token, anchorEl?: HTMLElement): void {
    if (cloneSource?.id === token.id) {
      cloneSource = null
    } else {
      resource.error = ''
      cloneSource = token
      cloneName = tx('common.clone.name', { name: token.name })
      cloneError = ''
      cloneAnchor = anchorEl
    }
  }

  async function revoke(token: Token, anchor: HTMLElement): Promise<void> {
    resource.error = ''
    try {
      const revoked = await confirmAt(anchor, {
        title: t('tokens.actions.revoke_title'),
        body: `${t('tokens.actions.revoke_confirm')} "${token.name}"? ${t('common.undo.cannot_undo')}`,
        confirmLabel: t('tokens.actions.revoke'),
        busyLabel: t('tokens.actions.revoking'),
        run: () => api.tokens.delete(token.id),
      })
      if (revoked) await resource.reload()
    } catch (e) {
      resource.error = getErrorMessage(e)
    }
  }

  async function regenerate(token: Token, anchor: HTMLElement): Promise<void> {
    resource.error = ''
    try {
      const outcome: {
        token: Token | null
        credentials: Array<{ id: string; provider_id: string }>
      } = { token: null, credentials: [] }
      const regenerated = await confirmAt(anchor, {
        title: t('tokens.actions.regenerate_title'),
        body: `${t('tokens.actions.regenerate_for')} "${token.name}"? ${t('tokens.actions.regenerate_warning')}`,
        confirmLabel: t('tokens.actions.regenerate'),
        busyLabel: t('tokens.actions.regenerating'),
        run: async () => {
          const result = await api.tokens.regenerate(token.id)
          outcome.token = result
          const rules = result.rules
          const needsCredentialList =
            !rules.allow_all_credentials && (rules.credential_scopes ?? []).some((scope: CredentialScope) => scope.all)
          if (needsCredentialList) {
            try {
              const listed: unknown = await api.credentials.list()
              const raw = Array.isArray(listed) ? listed : ((listed as { credentials?: unknown[] } | null)?.credentials ?? [])
              outcome.credentials = Array.isArray(raw) ? (raw as Array<{ id: string; provider_id: string }>) : []
            } catch {
              outcome.credentials = []
            }
          }
        },
      })
      if (!regenerated) return
      await resource.reload()
      const rotated = outcome.token
      const tokenSecret = rotated?.token ?? rotated?.token_hash ?? null
      if (!tokenSecret) {
        resource.error = t('tokens.errors.missing_secret')
        return
      }
      modal.open({
        title: t('tokens.actions.regenerate_title'),
        subtitle: t('tokens.success.regenerated_done'),
        size: 'lg',
        severity: 'medium',
        buttons: [{ label: t('common.actions.done'), buttonStyle: 'prominent', onclick: () => modal.close() }],
        content: TokenSuccessView,
        props: {
          token: tokenSecret,
          tokenName: rotated?.name || token.name,
          mode: 'regenerate',
          scopeLabel: resolveTokenScopeLabel(rotated?.rules ?? token.rules, outcome.credentials, t, n),
        },
      })
    } catch (e) {
      resource.error = getErrorMessage(e)
    }
  }

  function fmt(d: string): string {
    return new Date(d).toISOString().slice(0, 10)
  }

  let isCloneReady = $derived(!!cloneName.trim() && !!cloneSource && !cloneSaving)

  function getUsage(tokenId: string): number {
    return resource.data.tokenUsage[tokenId]?.requests || 0
  }

</script>

{#snippet lastUsed(tok: Token)}
  {@const at = resource.data.tokenUsage[tok.id]?.last_used}
  {#if at}<RelativeTime date={at} />{:else}—{/if}
{/snippet}

{#snippet tokenActions(tok: Token)}
  <HStack halign="end">
    <Button buttonStyle="text" icon={{ name: 'refresh' }} title={t('tokens.actions.regenerate')} ariaLabel={t('tokens.actions.regenerate')}
      onclick={(e) => void regenerate(tok, e.currentTarget as HTMLElement)} />
    <Button buttonStyle="text" icon={{ name: 'payments' }} title={t('tokens.budget.title')} ariaLabel={t('tokens.budget.title')}
      onclick={() => openBudget(tok)} />
    <Button buttonStyle="text" icon={{ name: 'content_copy' }} title={t('tokens.actions.clone')} ariaLabel={t('tokens.actions.clone')}
      onclick={(e) => openClone(tok, e.currentTarget as HTMLElement)} />
    <Button buttonStyle="text" icon={{ name: 'edit' }} title={t('common.actions.edit')} ariaLabel={t('common.actions.edit')}
      onclick={() => openEdit(tok)} />
    <DeleteButton label={t('tokens.actions.revoke')} onclick={(e) => void revoke(tok, e.currentTarget as HTMLElement)} />
  </HStack>
{/snippet}

<Header title={t('tokens.list.title')} subtitle={t('tokens.list.subtitle')} primary={{ id: 'new', text: t('tokens.actions.new'), icon: 'add', onclick: openCreate }} />

<Section grow>
  {#if resource.error}
    <Banner tint="danger" text={resource.error} />
  {/if}

  {#if newTokenSecret}
    <VStack spacing="tight">
      <Text tint="success" size="sm">{t('tokens.success.copy_warning')}</Text>
      <CodeBlock text={newTokenSecret} />
    </VStack>
  {/if}

  <SearchField bind:value={query} placeholder={t('tokens.search.placeholder')} />

  <Table
    columns={tokenColumns}
    rows={visibleTokens}
    rowKey={(tok) => (tok as Token).id}
    loading={resource.loading}
    lazy
    grow
  >
    {#snippet card({ row })}
      {@const tok = row as Token}
      {@const budget = budgetOf(tok)}
      <HStack valign="center">
        <VStack spacing="tight" grow>
          <Text variant="value">{tok.name}</Text>
          <Text variant="caption">{fmt(tok.created_at)} · {@render lastUsed(tok)} · {n(getUsage(tok.id), 'units.api_call.one', 'units.api_call.many')}{budget ? ` · ${budgetText(budget)}` : ''}</Text>
        </VStack>
        {@render tokenActions(tok)}
      </HStack>
    {/snippet}
    {#snippet cell({ column, row })}
      {@const tok = row as Token}
      {#if column.key === 'name'}
        <Text size="md" weight="medium">{tok.name}</Text>
      {:else if column.key === 'created'}
        <Text size="sm" foregroundStyle="secondary">{fmt(tok.created_at)}</Text>
      {:else if column.key === 'used'}
        <Text size="sm">{@render lastUsed(tok)}</Text>
        <Text size="sm" foregroundStyle="secondary">{n(getUsage(tok.id), 'units.api_call.one', 'units.api_call.many')}</Text>
      {:else if column.key === 'budget'}
        {@const budget = budgetOf(tok)}
        {#if budget}
          <VStack spacing="tight">
            <Text size="sm" lineLimit={1}>{budgetText(budget)}</Text>
            <LevelBar percent={budgetPercent(budget)} tint={remainingTint(budgetPercent(budget))} label={budgetText(budget)} />
          </VStack>
        {:else}
          <Text size="sm" foregroundStyle="tertiary">—</Text>
        {/if}
      {:else if column.key === 'actions'}
        {@render tokenActions(tok)}
      {/if}
    {/snippet}
    {#snippet empty()}
      {#if resource.data.tokens.length === 0}
        <ContentUnavailable title={t('tokens.list.empty')} caption={t('tokens.create.api_desc')} />
      {:else}
        <ContentUnavailable title={t('tokens.list.no_match')} icon="search" />
      {/if}
    {/snippet}
  </Table>

  <FloatingView
    open={Boolean(cloneSource)}
    anchor={cloneAnchor}
    width="sm"
    onclose={() => { cloneSource = null; cloneError = '' }}
    label={t('tokens.actions.clone_title')}
  >
    {#snippet children({ close })}
      <VStack controlSize="sm">
        <Text variant="value">{t('tokens.actions.clone_title')}</Text>
        {#if cloneError}<Banner tint="danger" text={cloneError} />{/if}
        <TextField bind:value={cloneName} placeholder={t('tokens.create.name_placeholder')} size="md" />
        <HStack halign="end">
          <Button buttonStyle="text" onclick={close} disabled={cloneSaving}>{t('common.actions.cancel')}</Button>
          <Button
            buttonStyle="prominent"
            disabled={!isCloneReady}
            onclick={async () => {
              if (!isCloneReady || !cloneSource) return
              const name = cloneName.trim()
              cloneSaving = true
              try {
                const created: any = await api.tokens.create({ name, rules: cloneSource.rules } as any)
                newTokenSecret = created?.token ?? null
                close()
                cloneSource = null
                await resource.reload()
              } catch (e) {
                cloneError = getErrorMessage(e)
              } finally {
                cloneSaving = false
              }
            }}
          >
            {cloneSaving ? t('common.actions.creating') : t('common.actions.create')}
          </Button>
        </HStack>
      </VStack>
    {/snippet}
  </FloatingView>
</Section>
