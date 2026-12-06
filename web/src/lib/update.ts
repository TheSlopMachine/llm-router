// Self-update helpers shared by the settings card and the update page.
import { ApiRequestError } from './errors'
import { t, tx } from './i18n.svelte'
import type { TranslationKey } from './i18n/types'
import type { UpdateBlock, UpdateResult, UpdateStarted, UpdateStatus } from './types'

let startedHandler: (started: UpdateStarted) => void = () => {}

/** The app's answer to a started update: it shows the update page in place. */
export function onUpdateStarted(handler: (started: UpdateStarted) => void): void {
  startedHandler = handler
}

/** Shows the update page for a started update. */
export function showUpdatePage(started: UpdateStarted): void {
  startedHandler(started)
}

const blockHints: Record<Exclude<UpdateBlock, ''>, TranslationKey> = {
  container: 'settings.update.blocked_container.hint',
  development: 'settings.update.blocked_development.hint',
  no_command: 'settings.update.blocked_no_command.hint',
  updater_missing: 'settings.update.blocked_updater_missing.hint',
  foreground: 'settings.update.blocked_foreground.hint',
  needs_root: 'settings.update.blocked_needs_root.hint',
}

/** Why the router cannot update itself, or '' when it can. */
export function blockHint(status: UpdateStatus): string {
  return status.blocked ? tx(blockHints[status.blocked], { manager: status.manager }) : ''
}

/**
 * Reports a failed request to a router that is down: the request found no server, or a
 * reverse proxy in front of the router answered for it.
 */
export function routerDown(e: unknown): boolean {
  if (e instanceof ApiRequestError) return e.status === 502 || e.status === 503 || e.status === 504
  return e instanceof TypeError
}

/** The result of the update started at `requested`, or null while it runs. */
export function resultSince(status: UpdateStatus, requested: string): UpdateResult | null {
  const last = status.last
  return last && Date.parse(last.finished) >= Date.parse(requested) ? last : null
}

/** What a finished update did, in one sentence. */
export function outcomeText(result: UpdateResult, manager: string): string {
  switch (result.outcome) {
    case 'updated':
      return tx('settings.update.updated.status', { version: result.to ?? '' })
    case 'current':
      return manager ? tx('settings.update.current_package.status', { manager }) : t('settings.update.current.status')
    case 'failed':
      return tx('settings.update.failed.error', { error: result.error ?? '' })
  }
}
