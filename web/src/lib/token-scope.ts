// Token wizard display + scope predicates. Single owner for the step
// subtitle/validity chains, full-access checks, and scope summary labels.
import type { BackendTokenRules } from './token-rules'
import type { TokenRules } from './types'
import type { TranslationKey } from './i18n/types'

export function resolveTokenScopeLabel(
  rules: TokenRules | BackendTokenRules,
  credentials: Array<{ id: string; provider_id: string }>,
  t: (key: TranslationKey) => string,
  n: (count: number, one: TranslationKey, many: TranslationKey) => string
): { providers: string; models: string; credentials: string } {
  const allowAllProviders = !!rules.allow_all_providers
  const allowAllModels = !!rules.allow_all_models
  const allowAllCredentials = !!rules.allow_all_credentials
  const providerCount = (rules.allowed_providers ?? []).length
  const modelCount = (rules.allowed_models ?? []).length

  const coveredCredentialIds = new Set<string>(rules.allowed_credentials ?? [])
  for (const scope of rules.credential_scopes ?? []) {
    if (scope.all) {
      for (const credential of credentials) {
        if (credential.provider_id === scope.provider_id) coveredCredentialIds.add(credential.id)
      }
    } else {
      for (const id of scope.credential_ids ?? []) coveredCredentialIds.add(id)
    }
  }

  return {
    providers: allowAllProviders
      ? t('tokens.permissions.allow_all_providers')
      : n(providerCount, 'units.provider.one', 'units.provider.many'),
    models: allowAllModels
      ? t('tokens.permissions.allow_all_models')
      : n(modelCount, 'units.model.one', 'units.model.many'),
    credentials: allowAllCredentials
      ? t('credentials.all')
      : n(coveredCredentialIds.size, 'units.credential.one', 'units.credential.many'),
  }
}

export function hasFullAccess(r: BackendTokenRules | Record<string, unknown>): boolean {
  const rec = r as Record<string, unknown>
  return !!rec.allow_all_providers && !!rec.allow_all_models && !!rec.allow_all_credentials
}

export function resolveWizardSubtitle(wizardStep: number, tokenName: string, t: (key: TranslationKey) => string): string {
  if (wizardStep === 4) return t('tokens.success.created_done')
  const name = tokenName.trim()
  if (name) return name
  return `${t('misc.step')} ${wizardStep} ${t('misc.of_4')}`
}

export function resolveStepValidity(
  wizardStep: number,
  flags: { step1Valid: boolean; step2Valid: boolean; step3Valid: boolean }
): boolean {
  if (wizardStep === 1) return flags.step1Valid
  if (wizardStep === 2) return flags.step2Valid
  if (wizardStep === 3) return flags.step3Valid
  return true
}

export function resolveModelId(m: {
  kind: string
  id: string
  fullId?: string
  providerId?: string
}): string {
  if (m.kind === 'virtual') return `virtual/${m.id}`
  if (m.fullId) return m.fullId
  if (m.providerId) return `${m.providerId}/${m.id}`
  return m.id
}
