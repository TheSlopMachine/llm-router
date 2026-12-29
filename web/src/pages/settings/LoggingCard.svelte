<script lang="ts">
  // Minimum log level of the router. A choice saves and applies at once.
  import { onMount } from 'svelte'
  import { Banner, Card, Field, Form, Picker } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import type { RouterConfiguration } from '$lib/types'

  const LEVELS = [
    { value: 'debug', label: 'metrics.logs.severity_debug.label' },
    { value: 'info', label: 'metrics.logs.severity_info.label' },
    { value: 'warn', label: 'metrics.logs.severity_warn.label' },
    { value: 'error', label: 'metrics.logs.severity_error.label' },
  ] as const

  let { initialConfig, initialError = '' }: {
    initialConfig?: Pick<RouterConfiguration, 'log_level' | 'effective_log_level'> | null
    initialError?: string
  } = $props()

  let storedLevel = $derived(initialConfig?.log_level ?? '')
  let effectiveLevel = $derived(initialConfig?.effective_log_level ?? '')
  let loaded = $derived(initialConfig !== undefined && initialConfig !== null)
  let saving = $state(false)
  let error = $derived(initialError)

  const selectedLevel = $derived(storedLevel || effectiveLevel)
  const levelOptions = $derived(LEVELS.map((level) => ({ value: level.value, label: t(level.label) })))

  onMount(async () => {
    if (initialConfig !== undefined || initialError) return
    try {
      const configuration = await api.config.get()
      storedLevel = configuration.log_level ?? ''
      effectiveLevel = configuration.effective_log_level ?? ''
      loaded = true
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  async function save(log_level: string): Promise<void> {
    if (saving || log_level === selectedLevel) return
    const previousStored = storedLevel
    const previousEffective = effectiveLevel
    storedLevel = log_level
    effectiveLevel = log_level
    saving = true
    error = ''
    try {
      const configuration = { ...(await api.config.get()), log_level }
      await api.config.update(configuration)
    } catch (e) {
      storedLevel = previousStored
      effectiveLevel = previousEffective
      error = getErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

<Card title={t('settings.logging.title')}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <Form>
    <Field label={t('settings.logging.level.label')}>
      <Picker
        pickerStyle="segmented"
        value={selectedLevel}
        options={levelOptions}
        disabled={!loaded || saving}
        onchange={(level) => void save(level)}
      />
    </Field>
  </Form>
</Card>
