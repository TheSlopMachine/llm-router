// Credential disablement predicates. Single owner for the
// `disabled && disabled_by === ...` chains in ProviderDetailPage.
import type { Credential } from './types'

export function isAutoDisabled(cred: Credential): boolean {
  return !!cred.disabled && (cred.disabled_by === 'system' || cred.disabled_by === 'healthcheck')
}

export function isPluginDisabled(cred: Credential): boolean {
  return !!cred.disabled && cred.disabled_by === 'plugin'
}
