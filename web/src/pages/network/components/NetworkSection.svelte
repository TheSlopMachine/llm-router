<script lang="ts">
  import { Banner, Button, ContentUnavailable, DeleteButton, HStack, Label, List, ListRow, RelativeTime, Section, Spacer, StatusDot, Table, Text, VStack, confirmAt, toast, type TableColumn } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { openFormModal } from '$lib/modal-helpers'
  import { n, t, tx } from '$lib/i18n.svelte'
  import type { Network, NetworkMember, NetworkShare } from '$lib/types'
  import { networkErrorMessage, problemText } from '../network'
  import InviteModal from './InviteModal.svelte'
  import NodeSettingsModal from './NodeSettingsModal.svelte'
  import ShareModal from './ShareModal.svelte'

  let { network, onchanged }: { network: Network; onchanged: () => void | Promise<void> } = $props()

  const memberColumns: TableColumn[] = [
    { key: 'node', title: t('network.members.node'), width: '1fr', priority: 1 },
    { key: 'connection', title: t('network.members.connection'), width: 'var(--fui-table-col-xl)', priority: 1 },
    { key: 'address', title: t('network.members.address'), width: '1fr', priority: 3 },
    { key: 'sharing', title: t('network.members.sharing'), width: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'traffic', title: t('network.members.traffic'), width: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'actions', title: t('common.labels.actions'), width: 'auto', align: 'right', priority: 1 },
  ]

  const shareColumns: TableColumn[] = [
    { key: 'provider', title: t('network.shares.provider'), width: '1fr', priority: 1 },
    { key: 'models', title: t('network.shares.models'), width: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'keys', title: t('network.shares.keys'), width: 'var(--fui-table-col-xl)', priority: 2 },
    { key: 'limit', title: t('network.shares.limit'), width: 'var(--fui-table-col-lg)', priority: 3 },
    { key: 'served', title: t('network.shares.served'), width: 'var(--fui-table-col-lg)', priority: 3 },
    { key: 'actions', title: t('common.labels.actions'), width: 'auto', align: 'right', priority: 1 },
  ]

  let removed = $derived(Boolean(network.removed_by))
  let subtitle = $derived(`${n(network.members.length, 'units.node.one', 'units.node.many')} · ${n(network.model_count, 'units.model.one', 'units.model.many')}`)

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

  function keysText(share: NetworkShare): string {
    return share.all_credentials ? t('network.shares.all_keys') : tx('network.shares.keys_of', { picked: share.credential_ids.length, total: share.total_keys })
  }
</script>

{#snippet sectionActions()}
  <HStack halign="end">
    {#if !removed}
      <Button buttonStyle="text" icon={{ name: 'group_add' }} text={t('network.actions.invite')} onclick={openInvite} />
      <Button buttonStyle="text" icon={{ name: 'settings' }} title={t('network.actions.settings')} ariaLabel={t('network.actions.settings')} onclick={openSettings} />
    {/if}
    <Button buttonStyle="text" icon={{ name: 'logout' }} title={t('network.actions.leave')} ariaLabel={t('network.actions.leave')}
      onclick={(e) => void leave(e.currentTarget as HTMLElement)} />
  </HStack>
{/snippet}

{#snippet connection(member: NetworkMember)}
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

{#snippet address(member: NetworkMember)}
  {#if !member.address}
    <Text size="sm" foregroundStyle="secondary">{t('network.members.outbound_only')}</Text>
  {:else}
    <Text size="sm">{member.address}</Text>
    {#if !member.reachable}<Text size="sm" foregroundStyle="secondary">{t('network.members.unverified')}</Text>{/if}
  {/if}
{/snippet}

{#snippet memberName(member: NetworkMember)}
  {@const problem = problemText(member)}
  <Text size="md" weight="medium">{member.name}</Text>
  {#if problem}
    <Label text={problem} tint="warning" icon="error" />
  {:else if member.admitted_by && !member.local}
    <Text size="sm" foregroundStyle="secondary">{tx('network.members.admitted_by', { name: member.admitted_by })}</Text>
  {/if}
{/snippet}

<Section title={network.name} {subtitle} actions={sectionActions}>
  <VStack>
    {#if removed}
      <Banner tint="warning" text={tx('network.removed.banner', { name: network.removed_by ?? '' })} />
    {/if}
    <Text variant="caption">{t('network.notice.consume')}</Text>

    <Table columns={memberColumns} rows={network.members} rowKey={(row) => (row as NetworkMember).node_id}>
      {#snippet card({ row })}
        {@const member = row as NetworkMember}
        <HStack valign="center">
          <VStack spacing="tight">{@render memberName(member)}</VStack>
          <Spacer />
          {@render connection(member)}
        </HStack>
        <Text variant="caption">{n(member.providers, 'units.provider.one', 'units.provider.many')} · {n(member.free_keys, 'units.free_key.one', 'units.free_key.many')}</Text>
      {/snippet}
      {#snippet cell({ column, row })}
        {@const member = row as NetworkMember}
        {#if column.key === 'node'}
          {@render memberName(member)}
        {:else if column.key === 'connection'}
          {@render connection(member)}
        {:else if column.key === 'address'}
          {@render address(member)}
        {:else if column.key === 'sharing'}
          <Text size="sm">{n(member.providers, 'units.provider.one', 'units.provider.many')}</Text>
          <Text size="sm" foregroundStyle="secondary">{n(member.free_keys, 'units.free_key.one', 'units.free_key.many')}</Text>
        {:else if column.key === 'traffic'}
          {#if member.local}
            <Text size="sm" foregroundStyle="secondary">-</Text>
          {:else}
            <Text size="sm">{tx('network.members.served', { count: member.served })}</Text>
            <Text size="sm" foregroundStyle="secondary">{tx('network.members.sent', { count: member.sent })}</Text>
          {/if}
        {:else if column.key === 'actions'}
          {#if !member.local && !removed}
            <DeleteButton label={t('network.actions.remove_member')} onclick={(e) => void removeMember(member, e.currentTarget as HTMLElement)} />
          {/if}
        {/if}
      {/snippet}
    </Table>

    {#if network.invites.length > 0}
      <List>
        {#each network.invites as invite (invite.id)}
          <ListRow title={t('network.invites.title')} subtitle={n(invite.uses_left, 'units.use_left.one', 'units.use_left.many')} icon="key">
            {#snippet trailing()}
              <HStack valign="center">
                <Text size="sm" foregroundStyle="secondary">{t('network.invites.expires')} <RelativeTime date={invite.expires_at} /></Text>
                <DeleteButton label={t('network.actions.revoke_invite')} onclick={() => void revokeInvite(invite.id)} />
              </HStack>
            {/snippet}
          </ListRow>
        {/each}
      </List>
    {/if}
  </VStack>
</Section>

{#snippet shareActions()}
  {#if !removed}
    <Button buttonStyle="text" icon={{ name: 'share' }} text={t('network.actions.share')} onclick={() => openShare()} />
  {/if}
{/snippet}

<Section title={t('network.shares.title')} count={network.shares.length} actions={shareActions}>
  <VStack>
    <Text variant="caption">{t('network.notice.share')}</Text>
    <Table columns={shareColumns} rows={network.shares} rowKey={(row) => (row as NetworkShare).id}>
      {#snippet card({ row })}
        {@const share = row as NetworkShare}
        <HStack valign="center">
          <Text variant="value">{share.provider_name}</Text>
          <Spacer />
          <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('common.actions.edit')} title={t('common.actions.edit')} onclick={() => openShare(share)} />
          <DeleteButton label={t('network.actions.stop_sharing')} onclick={(e) => void stopSharing(share, e.currentTarget as HTMLElement)} />
        </HStack>
        <Text variant="caption">{keysText(share)} · {tx('network.shares.free', { count: share.free_keys })}</Text>
      {/snippet}
      {#snippet cell({ column, row })}
        {@const share = row as NetworkShare}
        {#if column.key === 'provider'}
          <Text size="md" weight="medium">{share.provider_name}</Text>
        {:else if column.key === 'models'}
          <Text size="sm">{share.all_models ? t('network.shares.all_models') : n(share.models.length, 'units.model.one', 'units.model.many')}</Text>
        {:else if column.key === 'keys'}
          <Text size="sm">{keysText(share)}</Text>
          <Text size="sm" foregroundStyle="secondary">{tx('network.shares.free', { count: share.free_keys })}</Text>
        {:else if column.key === 'limit'}
          <Text size="sm">{share.max_concurrent > 0 ? share.max_concurrent : t('network.shares.no_limit')}</Text>
        {:else if column.key === 'served'}
          <Text size="sm">{share.served}</Text>
        {:else if column.key === 'actions'}
          <HStack halign="end">
            <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('common.actions.edit')} title={t('common.actions.edit')} onclick={() => openShare(share)} />
            <DeleteButton label={t('network.actions.stop_sharing')} onclick={(e) => void stopSharing(share, e.currentTarget as HTMLElement)} />
          </HStack>
        {/if}
      {/snippet}
      {#snippet empty()}
        <ContentUnavailable icon="share" title={t('network.shares.empty')} caption={t('network.shares.empty_desc')} />
      {/snippet}
    </Table>
  </VStack>
</Section>
