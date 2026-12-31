import { Persisted, oneOf } from './persisted.svelte'
// Provider detail navigation mode: picked in Settings, kept in this browser.

export const navigationModes = ['tabs', 'scroll'] as const
export type NavigationMode = (typeof navigationModes)[number]

export const navigationMode = new Persisted<NavigationMode>('navigation-mode', 'scroll', {
  parse: oneOf(navigationModes),
})
