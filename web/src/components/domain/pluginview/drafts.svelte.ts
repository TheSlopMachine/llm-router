import { createContext } from 'svelte'

/** In-progress number field text that is not yet a valid value. */
export class NumberFieldDrafts {
  values = $state<Record<string, string>>({})
  errors = $state<Record<string, string>>({})
}

export const [getNumberFieldDrafts, setNumberFieldDrafts, hasNumberFieldDrafts] = createContext<NumberFieldDrafts>()
