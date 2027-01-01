<script lang="ts">
  // Upload size limit and remote URL downloads for attachments.
  import { onMount } from 'svelte'
  import { Banner, Button, Card, Field, Form, TextField, Toggle } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { getErrorMessage } from '$lib/errors'
  import { t } from '$lib/i18n.svelte'
  import type { RouterConfiguration } from '$lib/types'

  const DEFAULT_MAX_UPLOAD_MB = 32
  const MIN_MAX_UPLOAD_MB = 1
  const MAX_MAX_UPLOAD_MB = 512
  const BYTES_PER_MIB = 1024 * 1024

  let { initialConfig, initialError = '' }: {
    initialConfig?: Pick<RouterConfiguration, 'max_upload_bytes' | 'fetch_remote_urls'> | null
    initialError?: string
  } = $props()

  let maxUploadMb = $state(String(DEFAULT_MAX_UPLOAD_MB))
  let fetchRemoteUrls = $state(false)
  let loaded = $state(false)
  let saving = $state(false)
  let error = $state('')

  $effect(() => {
    if (initialError) error = initialError
    if (initialConfig !== undefined && initialConfig !== null && !loaded) {
      const bytes = initialConfig.max_upload_bytes ?? DEFAULT_MAX_UPLOAD_MB * BYTES_PER_MIB
      maxUploadMb = String(Math.max(MIN_MAX_UPLOAD_MB, Math.round(bytes / BYTES_PER_MIB)))
      fetchRemoteUrls = initialConfig.fetch_remote_urls === true
      loaded = true
    }
  })

  onMount(async () => {
    if (initialConfig !== undefined || initialError) return
    try {
      const configuration = await api.config.get()
      const bytes = configuration.max_upload_bytes ?? DEFAULT_MAX_UPLOAD_MB * BYTES_PER_MIB
      maxUploadMb = String(Math.max(MIN_MAX_UPLOAD_MB, Math.round(bytes / BYTES_PER_MIB)))
      fetchRemoteUrls = configuration.fetch_remote_urls === true
      loaded = true
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  async function saveLimit(): Promise<void> {
    if (saving) return
    const parsed = Number(maxUploadMb.trim())
    if (!Number.isInteger(parsed) || parsed < MIN_MAX_UPLOAD_MB || parsed > MAX_MAX_UPLOAD_MB) {
      error = t('settings.uploads.limit.invalid')
      return
    }
    saving = true
    error = ''
    try {
      const configuration = { ...(await api.config.get()), max_upload_bytes: parsed * BYTES_PER_MIB }
      await api.config.update(configuration)
    } catch (e) {
      error = getErrorMessage(e)
    } finally {
      saving = false
    }
  }

  async function saveRemoteFetch(fetch_remote_urls: boolean): Promise<void> {
    if (saving) return
    const previous = fetchRemoteUrls
    fetchRemoteUrls = fetch_remote_urls
    saving = true
    error = ''
    try {
      const configuration = { ...(await api.config.get()), fetch_remote_urls }
      await api.config.update(configuration)
    } catch (e) {
      fetchRemoteUrls = previous
      error = getErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

{#snippet saveLimitAction()}
  <Button buttonStyle="prominent" onclick={saveLimit} disabled={!loaded || saving}>
    {saving ? t('common.actions.saving') : t('common.actions.save')}
  </Button>
{/snippet}

<Card title={t('settings.uploads.title')} footer={saveLimitAction}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <Form>
    <Field label={t('settings.uploads.limit.label')}>
      <TextField id="max-upload-mb" bind:value={maxUploadMb} disabled={!loaded || saving} />
    </Field>

    <Toggle
      checked={fetchRemoteUrls}
      label={t('settings.uploads.remote_urls.label')}
      disabled={!loaded || saving}
      onchange={(checked) => void saveRemoteFetch(checked)}
    />
  </Form>
</Card>
