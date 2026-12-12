<script lang="ts">
  import { Banner, Field, Form, ModalChrome, TextField } from '@fuckyouryan/fui'
  import { api } from '$lib/api'
  import { t } from '$lib/i18n.svelte'
  import { networkErrorMessage } from '../network'

  let { onComplete, closeModal }: { onComplete: () => void | Promise<void>; closeModal: () => void } = $props()

  let name = $state('')
  let nodeName = $state('')
  let saving = $state(false)
  let error = $state('')

  async function create(): Promise<void> {
    if (!name.trim() || saving) return
    saving = true
    error = ''
    try {
      await api.networks.create({ name: name.trim(), node_name: nodeName.trim() })
      await onComplete()
    } catch (e) {
      error = networkErrorMessage(e)
    } finally {
      saving = false
    }
  }
</script>

<ModalChrome buttons={[
  { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal, disabled: saving },
  { label: saving ? t('common.actions.creating') : t('common.actions.create'), buttonStyle: 'prominent', onclick: create, disabled: saving || !name.trim() },
]} />

{#if error}
  <Banner tint="danger" text={error} />
{/if}
<Form>
  <Field label={t('network.create.name_label')}>
    <TextField bind:value={name} placeholder={t('network.create.name_placeholder')}
      onkeydown={(e: KeyboardEvent) => { if (e.key === 'Enter') void create() }} />
  </Field>
  <Field label={t('network.node_name.label')}>
    <TextField bind:value={nodeName} placeholder={t('network.node_name.placeholder')} />
  </Field>
</Form>
