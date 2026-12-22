// The unit of a provider meter.
import { t } from './i18n.svelte'
import type { TranslationKey } from './i18n/types'
import type { SurfaceMeter } from './types'

const CURRENCY = /^[A-Z]{3}$/

/** a meter in a currency is a balance */
export const isBalance = (meter: SurfaceMeter): boolean => CURRENCY.test(meter.unit)

const UNITS: Record<string, TranslationKey> = {
  requests: 'meters.unit.requests',
  tokens: 'meters.unit.tokens',
  input_tokens: 'meters.unit.input_tokens',
  output_tokens: 'meters.unit.output_tokens',
  credits: 'meters.unit.credits',
}

/** the name of a unit: the plugin's own, else the one of a known unit */
export function unitTitle(meter: SurfaceMeter): string {
  if (meter.unit_title !== '') return meter.unit_title
  return Object.hasOwn(UNITS, meter.unit) ? t(UNITS[meter.unit]) : meter.unit
}
