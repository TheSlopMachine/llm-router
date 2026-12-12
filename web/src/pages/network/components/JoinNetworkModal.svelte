<script lang="ts">
  import { Banner, Field, Form, Label, ModalChrome, Text, TextField } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { t, tx } from '$lib/i18n.svelte'
  import type { NetworkInvitePreview } from '$lib/types'
  import { networkErrorMessage } from '../network'

  let { onComplete, closeModal }: { onComplete: () => void | Promise<void>; closeModal: () => void } = $props()

  let code = $state('')
  let nodeName = $state('')
  let preview = $state.raw<NetworkInvitePreview | null>(null)
  let previewError = $state('')
  let joining = $state(false)
  let error = $state('')

  // Each paste or edit asks the backend to read the code; a stale answer for
  // older text is dropped.
  let previewFor = ''
  async function readCode(): Promise<void> {
    const text = code.trim()
    previewFor = text
    preview = null
    previewError = ''
    if (!text) return
    try {
      const answer = await api.networks.preview(text)
      if (previewFor === text) preview = answer
    } catch (e) {
      if (previewFor === text) previewError = networkErrorMessage(e)
    }
  }

  async function join(): Promise<void> {
    if (!preview || joining) return
    joining = true
    error = ''
    try {
      await api.networks.join({ invite: code.trim(), node_name: nodeName.trim() })
      await onComplete()
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      joining = false
    }
  }
</script>

<ModalChrome buttons={[
  { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: joining },
  { label: joining ? t('network.join.joining') : t('network.join.action'), buttonStyle: 'prominent', onclick: join, disabled: joining || !preview },
]} />

{#if error}
  <Banner tint="danger" text={error} />
{/if}
<Form>
  <Field label={t('network.join.code_label')}>
    <TextField bind:value={code} minRows={3} maxRows={6} placeholder={t('network.join.code_placeholder')} oninput={() => void readCode()} />
  </Field>
  {#if preview}
    <Label icon="hub" tint="accent" text={tx('network.join.preview', { network: preview.network_name, issuer: preview.issuer_name })} />
  {:else if previewError}
    <Label tint="danger" text={previewError} />
  {/if}
  <Field label={t('network.node_name.label')}>
    <TextField bind:value={nodeName} placeholder={t('network.node_name.placeholder')} />
  </Field>
  <Text variant="caption">{t('network.notice.consume')}</Text>
</Form>
