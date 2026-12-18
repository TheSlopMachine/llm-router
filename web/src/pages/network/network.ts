import { confirmAt, toast } from '@fuckyouryan/fui'
import { api } from '$lib/api'
import { errorCode, getErrorMessage, type ApiErrorCode } from '$lib/errors'
import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
import { openFormModal } from '$lib/modal-helpers'
import type { Network, NetworkMember } from '$lib/types'
import InviteModal from './components/InviteModal.svelte'
import NodeSettingsModal from './components/NodeSettingsModal.svelte'

type Changed = () => void | Promise<void>

export function openInvite(network: Network, onchanged: Changed): void {
  openFormModal(InviteModal, { title: t('network.invite.title'), props: { network }, onReload: () => void onchanged() })
}

export function openNodeSettings(network: Network, onchanged: Changed): void {
  openFormModal(NodeSettingsModal, { title: t('network.settings.title'), props: { network }, onReload: () => void onchanged() })
}

export async function leaveNetwork(network: Network, anchor: HTMLElement, onchanged: Changed): Promise<void> {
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

const ERROR_KEYS: Partial<Record<ApiErrorCode, TranslationKey>> = {
  invite_invalid: 'network.errors.invite_invalid',
  invite_expired: 'network.errors.invite_expired',
  invite_used: 'network.errors.invite_used',
  invite_unreachable: 'network.errors.invite_unreachable',
  invite_issuer_offline: 'network.errors.invite_issuer_offline',
  network_protocol_mismatch: 'network.errors.protocol_mismatch',
  network_already_joined: 'network.errors.already_joined',
  network_no_reachable_member: 'network.invite.no_address',
  provider_unshareable: 'network.errors.provider_unshareable',
}

/** The message of a failed network action: a known code reads in the UI language. */
export function networkErrorMessage(e: unknown): string {
  const code = errorCode(e)
  const key = code ? ERROR_KEYS[code] : undefined
  return key ? t(key) : getErrorMessage(e)
}

/** What the members table says about a member's problem, or '' without one. */
export function problemText(member: NetworkMember): string {
  const problem = member.problem ?? ''
  if (problem === 'protocol_mismatch') return t('network.problem.protocol_mismatch')
  if (problem === 'conflicting_records') return t('network.problem.conflicting_records')
  if (problem.startsWith('other_plugin:')) return tx('network.problem.other_plugin', { key: problem.slice('other_plugin:'.length) })
  return ''
}

/** Providers that can never be shared: they would route into a network again. */
export function shareableType(typeKey: string): boolean {
  return typeKey !== 'virtual' && typeKey !== 'network'
}
