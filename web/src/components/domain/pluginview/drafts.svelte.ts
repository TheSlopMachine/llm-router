import { createContext } from 'svelte'

export interface NumberFieldDraft {
  value: string
  error: string
  baseValue: number
}

/** In-progress number field text that is not yet a valid value. */
export class NumberFieldDrafts {
  entries = $state<Record<string, NumberFieldDraft>>({})
}

export const [getNumberFieldDrafts, setNumberFieldDrafts, hasNumberFieldDrafts] = createContext<NumberFieldDrafts>()
