<script lang="ts">
  import { Banner, Button, ContentUnavailable, DeleteButton, HStack, Label, RelativeTime, Section, SectionHeader, Spacer, StatusDot, Table, Text, VStack, confirmAt, toast, type TableColumn } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { openFormModal } from '$lib/modal-helpers'
  import { n, t, tx } from '$lib/i18n.svelte'
  import type { Network, NetworkInvite, NetworkMember, NetworkShare } from '$lib/types'
  import { networkErrorMessage, problemText } from '../network'
  import InviteModal from './InviteModal.svelte'
  import NodeSettingsModal from './NodeSettingsModal.svelte'
  import ShareModal from './ShareModal.svelte'

  let { network, onchanged }: { network: Network; onchanged: () => void | Promise<void> } = $props()

  // Open invites sit under the members in one table: both are seats in the network.
  type NodeRow = { kind: 'member'; member: NetworkMember } | { kind: 'invite'; invite: NetworkInvite }

  const nodeColumns: TableColumn[] = [
    { key: 'node', title: t('network.members.node'), width: '1fr', priority: 1 },
    { key: 'status', title: t('network.members.status'), width: 'var(--fui-table-col-xl)', priority: 1 },
    { key: 'sharing', title: t('network.members.sharing'), width: 'var(--fui-table-col-lg)', priority: 2 },
    { key: 'actions', title: t('common.labels.actions'), width: 'var(--fui-table-col-xs)', align: 'right', priority: 1 },
  ]

  const shareColumns: TableColumn[] = [
    { key: 'provider', title: t('network.shares.provider'), width: '1fr', priority: 1 },
    { key: 'scope', title: t('network.shares.scope'), width: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'limit', title: t('network.shares.limit'), width: 'var(--fui-table-col-lg)', priority: 3 },
    { key: 'served', title: t('network.shares.served'), width: 'var(--fui-table-col-lg)', priority: 3 },
    { key: 'actions', title: t('common.labels.actions'), width: 'var(--fui-table-col-md)', align: 'right', priority: 1 },
  ]

  // A node row is a name over an address; an open invite is one line in a row of the same height.
  const NODE_ROW_HEIGHT = 'calc(var(--fui-ctl-xl) + var(--fui-ctl-xs))'

  let removed = $derived(Boolean(network.removed_by))
  let subtitle = $derived(`${n(network.members.length, 'units.node.one', 'units.node.many')} · ${n(network.model_count, 'units.model.one', 'units.model.many')}`)
  let nodeRows = $derived<NodeRow[]>([
    ...network.members.map((member) => ({ kind: 'member' as const, member })),
    ...network.invites.map((invite) => ({ kind: 'invite' as const, invite })),
  ])

  function rowKey(row: NodeRow): string {
    return row.kind === 'member' ? row.member.node_id : row.invite.id
  }

  function openInvite(): void {
    openFormModal(InviteModal, { title: t('network.invite.title'), props: { network }, onReload: () => void onchanged() })
  }

  function openSettings(): void {
    openFormModal(NodeSettingsModal, { title: t('network.settings.title'), props: { network }, onReload: () => void onchanged() })
  }

  function openShare(share?: NetworkShare): void {
    openFormModal(ShareModal, {
      title: share ? t('network.share.edit_title') : t('network.share.title'),
      size: 'lg',
      props: { network, editingShare: share ?? null },
      onReload: () => void onchanged(),
    })
  }

  async function leave(anchor: HTMLElement): Promise<void> {
    try {
      const left = await confirmAt(anchor, {
        title: t('network.actions.leave'),
        body: tx('network.leave.confirm', { name: network.name }),
        confirmLabel: t('network.actions.leave'),
        busyLabel: t('network.actions.leaving'),
        run: () => api.networks.leave(network.id),
      })
      if (left) await onchanged()
    } catch (e) {
      toast.error(networkErrorMessage(e))
    }
  }

  async function removeMember(member: NetworkMember, anchor: HTMLElement): Promise<void> {
    try {
      const done = await confirmAt(anchor, {
        title: t('network.actions.remove_member'),
        body: tx('network.members.remove_confirm', { name: member.name }),
        confirmLabel: t('common.actions.remove'),
        busyLabel: t('network.actions.removing'),
        run: () => api.networks.removeMember(network.id, member.node_id),
      })
      if (done) await onchanged()
    } catch (e) {
      toast.error(networkErrorMessage(e))
    }
  }

  async function stopSharing(share: NetworkShare, anchor: HTMLElement): Promise<void> {
    try {
      const done = await confirmAt(anchor, {
        title: t('network.actions.stop_sharing'),
        body: tx('network.shares.stop_confirm', { name: share.provider_name }),
        confirmLabel: t('network.actions.stop_sharing'),
        busyLabel: t('network.actions.stopping'),
        run: () => api.networks.deleteShare(network.id, share.id),
      })
      if (done) await onchanged()
    } catch (e) {
      toast.error(networkErrorMessage(e))
    }
  }

  async function revokeInvite(inviteId: string): Promise<void> {
    try {
      await api.networks.revokeInvite(network.id, inviteId)
      await onchanged()
    } catch (e) {
      toast.error(networkErrorMessage(e))
    }
  }

  function scopeText(share: NetworkShare): string {
    const models = share.all_models ? t('network.shares.all_models') : n(share.models.length, 'units.model.one', 'units.model.many')
    const keys = share.all_credentials ? t('network.shares.all_keys') : tx('network.shares.keys_of', { picked: share.credential_ids.length, total: share.total_keys })
    return tx('network.shares.scope_value', { models, keys })
  }
</script>

{#snippet sectionActions()}
  <HStack halign="end">
    {#if !removed}
      <Button buttonStyle="text" icon={{ name: 'group_add' }} text={t('network.actions.invite')} onclick={openInvite} />
    {/if}
    <Button buttonStyle="text" icon={{ name: 'logout' }} text={t('network.actions.leave')}
      onclick={(e) => void leave(e.currentTarget as HTMLElement)} />
  </HStack>
{/snippet}

{#snippet status(member: NetworkMember)}
  {#if member.local}
    <Label text={t('network.members.this_node')} tint="accent" />
  {:else if member.connection === 'direct'}
    <HStack valign="center" spacing="tight">
      <StatusDot tint="success" label={t('network.connection.direct')} />
      <Text size="sm">{t('network.connection.direct')}</Text>
      <Text size="sm" foregroundStyle="secondary">{member.round_trip_millis} ms</Text>
    </HStack>
  {:else if member.connection === 'relayed'}
    <HStack valign="center" spacing="tight">
      <StatusDot tint="accent" label={tx('network.connection.relayed', { name: member.relay ?? '' })} />
      <Text size="sm">{tx('network.connection.relayed', { name: member.relay ?? '' })}</Text>
    </HStack>
  {:else}
    <HStack valign="center" spacing="tight">
      <StatusDot tint="neutral" label={t('network.connection.offline')} />
      <Text size="sm" foregroundStyle="secondary">{t('network.connection.offline')}</Text>
    </HStack>
  {/if}
{/snippet}

{#snippet node(member: NetworkMember)}
  {@const problem = problemText(member)}
  <!-- the problem sits beside the name: a node row stays two lines tall -->
  <HStack valign="center" spacing="tight">
    <Text size="md" weight="medium">{member.name}</Text>
    {#if problem}
      <Label text={problem} tint="warning" icon="error" />
    {/if}
  </HStack>
  <Text size="sm" foregroundStyle="secondary">{member.address || t('network.members.outbound_only')}</Text>
{/snippet}

{#snippet nodeActions(row: NodeRow)}
  {#if !removed}
    {#if row.kind === 'invite'}
      <DeleteButton label={t('network.actions.revoke_invite')} onclick={() => void revokeInvite(row.invite.id)} />
    {:else if row.member.local}
      <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('common.actions.edit')} title={t('common.actions.edit')} onclick={openSettings} />
    {:else}
      <DeleteButton label={t('network.actions.remove_member')} onclick={(e) => void removeMember(row.member, e.currentTarget as HTMLElement)} />
    {/if}
  {/if}
{/snippet}

{#snippet inviteNode()}
  <Text size="sm" foregroundStyle="secondary">{t('network.invites.title')}</Text>
{/snippet}

{#snippet inviteStatus(invite: NetworkInvite)}
  <Text size="sm" foregroundStyle="secondary">{t('network.invites.expires')} <RelativeTime date={invite.expires_at} /></Text>
{/snippet}

{#snippet shareActions()}
  {#if !removed}
    <Button buttonStyle="text" icon={{ name: 'share' }} text={t('network.actions.share')} onclick={() => openShare()} />
  {/if}
{/snippet}

{#snippet shareRowActions(share: NetworkShare)}
  {#if !removed}
    <HStack halign="end">
      <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('common.actions.edit')} title={t('common.actions.edit')} onclick={() => openShare(share)} />
      <DeleteButton label={t('network.actions.stop_sharing')} onclick={(e) => void stopSharing(share, e.currentTarget as HTMLElement)} />
    </HStack>
  {/if}
{/snippet}

<!-- the section takes the height left in the page: the nodes table hugs its rows, the shares take the rest -->
<Section title={network.name} {subtitle} actions={sectionActions} grow minHeight="var(--app-section-min-h)">
  <VStack spacing="section" grow>
    {#if removed}
      <Banner tint="warning" text={tx('network.removed.banner', { name: network.removed_by ?? '' })} />
    {/if}

    <Table columns={nodeColumns} rows={nodeRows} rowKey={(row) => rowKey(row as NodeRow)} lazy grow rowHeight={NODE_ROW_HEIGHT}>
      {#snippet card({ row })}
        {@const item = row as NodeRow}
        <HStack valign="center">
          {#if item.kind === 'member'}
            <VStack spacing="tight">{@render node(item.member)}</VStack>
            <Spacer />
            {@render status(item.member)}
          {:else}
            {@render inviteNode()}
            <Spacer />
            {@render inviteStatus(item.invite)}
          {/if}
          {@render nodeActions(item)}
        </HStack>
      {/snippet}
      {#snippet cell({ column, row })}
        {@const item = row as NodeRow}
        {#if column.key === 'actions'}
          {@render nodeActions(item)}
        {:else if item.kind === 'invite'}
          {#if column.key === 'node'}
            {@render inviteNode()}
          {:else if column.key === 'status'}
            {@render inviteStatus(item.invite)}
          {/if}
        {:else if column.key === 'node'}
          {@render node(item.member)}
        {:else if column.key === 'status'}
          {@render status(item.member)}
        {:else if column.key === 'sharing'}
          <Text size="sm">{n(item.member.providers, 'units.provider.one', 'units.provider.many')}</Text>
        {/if}
      {/snippet}
    </Table>

    <VStack grow minHeight="var(--app-section-min-h-compact)">
      <SectionHeader title={t('network.shares.title')} count={network.shares.length} actions={shareActions} />
      <Table columns={shareColumns} rows={network.shares} rowKey={(row) => (row as NetworkShare).id} lazy grow>
        {#snippet card({ row })}
          {@const share = row as NetworkShare}
          <HStack valign="center">
            <VStack spacing="tight">
              <Text variant="value">{share.provider_name}</Text>
              <Text variant="caption">{scopeText(share)}</Text>
            </VStack>
            <Spacer />
            {@render shareRowActions(share)}
          </HStack>
        {/snippet}
        {#snippet cell({ column, row })}
          {@const share = row as NetworkShare}
          {#if column.key === 'provider'}
            <Text size="md" weight="medium">{share.provider_name}</Text>
          {:else if column.key === 'scope'}
            <Text size="sm">{scopeText(share)}</Text>
          {:else if column.key === 'limit'}
            <Text size="sm">{share.max_concurrent > 0 ? share.max_concurrent : t('network.shares.no_limit')}</Text>
          {:else if column.key === 'served'}
            <Text size="sm">{share.served}</Text>
          {:else if column.key === 'actions'}
            {@render shareRowActions(share)}
          {/if}
        {/snippet}
        {#snippet empty()}
          <ContentUnavailable icon="share" title={t('network.shares.empty')} caption={t('network.shares.empty_desc')} />
        {/snippet}
      </Table>
    </VStack>
  </VStack>
</Section>
