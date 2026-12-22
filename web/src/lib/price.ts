// The list price of a model as text.
import { locale, t, tx } from './i18n.svelte'
import type { ModelPricing, PriceSource } from './types'

/** Prices per token go below a cent, so a price keeps the decimals it has. */
function money(value: number, currency: string): string {
  return new Intl.NumberFormat(locale(), {
    style: 'currency', currency, currencyDisplay: 'narrowSymbol', minimumFractionDigits: 2, maximumFractionDigits: 4,
  }).format(value)
}

/** "$3.00 / $15.00" for input and output tokens, or the price of a request, an image or a second; '' without one */
export function priceText(pricing: ModelPricing | undefined): string {
  if (pricing === undefined) return ''
  const { currency, input, output } = pricing
  const part = (value: number | undefined): string => (value === undefined ? '-' : money(value, currency))
  if (input !== undefined || output !== undefined) return `${part(input)} / ${part(output)}`
  if (pricing.request !== undefined) return tx('models.price.request.label', { price: money(pricing.request, currency) })
  if (pricing.image_output !== undefined) return tx('models.price.image.label', { price: money(pricing.image_output, currency) })
  if (pricing.second !== undefined) return tx('models.price.second.label', { price: money(pricing.second, currency) })
  return ''
}

/** what the numbers of priceText mean and who states them */
export function priceHint(pricing: ModelPricing, source: PriceSource): string {
  const origin = t(source === 'provider' ? 'models.price.provider.hint' : 'models.price.catalog.hint')
  return pricing.input === undefined && pricing.output === undefined ? origin : `${t('models.price.tokens.hint')}. ${origin}`
}
