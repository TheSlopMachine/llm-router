// Labels of the backup sections, item kinds and warnings, shared by the data page and both wizards.
import { t, tx, type TranslationKey } from '$lib/i18n.svelte'
import type { BackupItemCounts, BackupSection, BackupSectionCounts, BackupWarning } from '$lib/types'

const sectionTitleKeys: Record<BackupSection, TranslationKey> = {
  settings: 'data.section.settings.title',
  docker: 'data.section.docker.title',
  plugins: 'data.section.plugins.title',
  proxy: 'data.section.proxy.title',
  providers: 'data.section.providers.title',
  virtual_models: 'data.section.virtual_models.title',
  tokens: 'data.section.tokens.title',
  discovered_proxies: 'data.section.discovered_proxies.title',
}

const kindLabelKeys: Record<BackupItemCounts['kind'], TranslationKey> = {
  settings: 'data.kind.settings.label',
  docker_connection: 'data.kind.docker_connection.label',
  registries: 'data.kind.registries.label',
  repositories: 'data.kind.repositories.label',
  plugins: 'data.kind.plugins.label',
  proxy_settings: 'data.kind.proxy_settings.label',
  proxy_pools: 'data.kind.proxy_pools.label',
  providers: 'data.kind.providers.label',
  credentials: 'data.kind.credentials.label',
  virtual_models: 'data.kind.virtual_models.label',
  tokens: 'data.kind.tokens.label',
  discovered_proxies: 'data.kind.discovered_proxies.label',
}

const warningKeys: Record<BackupWarning['code'], TranslationKey> = {
  missing_plugin: 'data.import.warning.missing_plugin.desc',
  missing_proxy_pool: 'data.import.warning.missing_proxy_pool.desc',
  missing_provider: 'data.import.warning.missing_provider.desc',
  missing_credential: 'data.import.warning.missing_credential.desc',
  older_plugin: 'data.import.warning.older_plugin.desc',
  plugin_type_taken: 'data.import.warning.plugin_type_taken.desc',
}

export function sectionTitle(section: BackupSection): string {
  return t(sectionTitleKeys[section])
}

export function warningText(warning: BackupWarning): string {
  return tx(warningKeys[warning.code], { item: warning.item, target: warning.target })
}

/** "Credentials: 3 new, 1 changed" per kind, joined; the nothing label when no kind has items. */
export function countsSummary(counts: BackupSectionCounts): string {
  const parts = counts.items
    .map((item) => {
      const numbers = [
        item.created && tx('data.import.created.label', { count: item.created }),
        item.updated && tx('data.import.updated.label', { count: item.updated }),
        item.removed && tx('data.import.removed.label', { count: item.removed }),
        item.unchanged && tx('data.import.unchanged.label', { count: item.unchanged }),
      ].filter(Boolean)
      return numbers.length ? `${t(kindLabelKeys[item.kind])}: ${numbers.join(', ')}` : ''
    })
    .filter(Boolean)
  return parts.length ? parts.join('; ') : t('data.import.nothing.label')
}

/** The number of stored items an import removes. */
export function removedCount(sections: BackupSectionCounts[]): number {
  return sections.reduce((total, section) => total + section.items.reduce((sum, item) => sum + item.removed, 0), 0)
}
