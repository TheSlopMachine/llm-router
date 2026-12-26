<script lang="ts">
  import { onMount } from 'svelte'
  import { Banner, Button, Card, Chip, DeleteButton, Field, Form, HStack, List, ListRow, Text, VStack, modal, reveal } from '@fuckyouryan/fui'
  import DockerWizard from '../../components/domain/DockerWizard.svelte'
  import RegistryLoginModal from './RegistryLoginModal.svelte'
  import { api } from '$lib/api'
  import { openFormModal } from '$lib/modal-helpers'
  import { t } from '$lib/i18n.svelte'
  import { errorCode, getErrorMessage } from '$lib/errors'
  import { stageHint } from '$lib/docker'
  import type { DockerConnection, DockerConnectionTest, DockerRegistry, DockerStage } from '$lib/types'

  let { initialConnection, initialRegistries, initialError = '' }: {
    initialConnection?: DockerConnection | null
    initialRegistries?: DockerRegistry[]
    initialError?: string
  } = $props()

  let connection = $derived<DockerConnection | null>(initialConnection ?? null)
  let test = $state<DockerConnectionTest | null>(null)
  let testError = $state('')
  let testStage = $state<DockerStage | undefined>(undefined)
  let testing = $state(false)
  let error = $derived(initialError)
  /** offer disconnect anyway after host object cleanup failed */
  let cleanupRetry = $state(false)
  let disconnecting = $state(false)
  let registries = $derived<DockerRegistry[]>(initialRegistries ?? [])

  const configured = $derived(!!connection?.endpoint)
  const connectionMeta = $derived.by(() => {
    const parts: string[] = []
    if (test) {
      parts.push(`Docker ${test.server_version}`, test.dial_mode, test.operating_system, test.architecture)
      if (test.gpu) parts.push(t('settings.docker.gpu_available.status'))
    }
    if (connection?.wsl_distribution) parts.push(`WSL ${connection.wsl_distribution}`)
    return parts.join(' · ')
  })

  onMount(async () => {
    if (initialConnection !== undefined || initialError) {
      if (connection?.endpoint) await runTest()
      return
    }
    try {
      const [stored, logins] = await Promise.all([api.docker.connection(), api.docker.registries()])
      connection = stored
      registries = logins
      if (stored.endpoint) await runTest()
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  async function reload(): Promise<void> {
    connection = await api.docker.connection()
  }

  async function runTest(): Promise<void> {
    testing = true
    testError = ''
    testStage = undefined
    test = null
    const answer = await api.docker.testConnection()
    if (answer.ok) {
      test = answer.result
    } else {
      testError = answer.error
      testStage = answer.stage
    }
    testing = false
  }

  function openWizard(): void {
    modal.open({
      title: t('settings.docker.wizard.title'),
      content: DockerWizard,
      size: 'md',
      severity: 'medium',
      props: { onComplete: async () => { await reload(); await runTest() } },
    })
  }

  function clearConnectionPayload() {
    return {
      endpoint: '',
      namespace: connection?.namespace ?? '',
      dial_mode: connection?.dial_mode ?? 'auto',
      gateway_image: connection?.gateway_image ?? '',
      ssh_host_key: '',
      wsl_distribution: '',
      ssh_private_key: '',
      ssh_passphrase: '',
      tls_ca: '',
      tls_certificate: '',
      tls_key: '',
    }
  }

  async function disconnect(leaveHostObjects = false): Promise<void> {
    if (disconnecting) return
    if (!leaveHostObjects) {
      const confirmed = await modal.confirm({
        title: t('settings.docker.disconnect.action'),
        message: t('settings.docker.disconnect.hint'),
        confirmText: t('settings.docker.disconnect.action'),
        confirmRole: 'destructive',
      })
      if (!confirmed || disconnecting) return
    }
    disconnecting = true
    error = ''
    cleanupRetry = false
    try {
      connection = await api.docker.saveConnection(clearConnectionPayload(), leaveHostObjects)
      test = null
      testError = ''
    } catch (e) {
      error = getErrorMessage(e)
      cleanupRetry = errorCode(e) === 'docker_cleanup_failed'
    } finally {
      disconnecting = false
    }
  }

  function openRegistryModal(): void {
    error = ''
    openFormModal(RegistryLoginModal, {
      title: t('settings.docker.registry_add.title'),
      size: 'sm',
      onReload: () => void reloadRegistries(),
    })
  }

  async function reloadRegistries(): Promise<void> {
    try {
      registries = await api.docker.registries()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }

  async function deleteRegistry(host: string): Promise<void> {
    error = ''
    try {
      await api.docker.deleteRegistry(host)
      registries = await api.docker.registries()
    } catch (e) {
      error = getErrorMessage(e)
    }
  }
</script>

<Card title={t('settings.docker.title')}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}
  {#if cleanupRetry}
    <div transition:reveal>
      <HStack valign="center" wrap>
        <Text grow size="sm" foregroundStyle="secondary">{t('settings.docker.leave_objects.hint')}</Text>
        <Button buttonStyle="text" role="destructive" onclick={() => void disconnect(true)} disabled={disconnecting} loading={disconnecting}>{t('settings.docker.disconnect_anyway.action')}</Button>
      </HStack>
    </div>
  {/if}

  <Form>
    <Field label={t('settings.docker.step_details.label')}>
      {#if !configured}
        <HStack>
          <Button buttonStyle="prominent" icon={{ name: 'add' }} text={t('settings.docker.setup.action')} onclick={openWizard} disabled={disconnecting} />
        </HStack>
      {:else if connection}
        <VStack>
          <List>
            <ListRow title={connection.endpoint} subtitle={connectionMeta || undefined}>
              {#snippet accessories()}
                {#if testing}
                  <Chip text={t('settings.docker.testing.status')} size="sm" tint="warning" />
                {:else if test}
                  <Chip text={t('settings.docker.connected.status')} size="sm" tint="success" />
                {:else if testError}
                  <Chip text={t('settings.docker.failed.status')} size="sm" tint="danger" />
                {/if}
              {/snippet}
              {#snippet trailing()}
                <Button buttonStyle="text" icon={{ name: 'refresh' }} ariaLabel={t('settings.docker.test.action')} title={t('settings.docker.test.action')} onclick={() => void runTest()} disabled={testing || disconnecting} />
                <Button buttonStyle="text" icon={{ name: 'edit' }} ariaLabel={t('settings.docker.change.action')} title={t('settings.docker.change.action')} onclick={openWizard} disabled={disconnecting} />
                <DeleteButton label={t('settings.docker.disconnect.action')} onclick={() => void disconnect()} disabled={disconnecting} />
              {/snippet}
              {#if connection.ssh_host_key_fingerprint}
                <Text mono size="xs" foregroundStyle="secondary">{connection.ssh_host_key_fingerprint}</Text>
              {/if}
            </ListRow>
          </List>
          {#if testError}
            <Banner tint="danger" text={testError} />
            {#if testStage}
              <Text size="sm" foregroundStyle="secondary">{stageHint(testStage)}</Text>
            {/if}
          {/if}
        </VStack>
      {/if}
    </Field>

    <Field label={t('settings.docker.registries.title')}>
      <VStack>
        {#if registries.length > 0}
          <List>
            {#each registries as registry (registry.host)}
              <ListRow title={registry.host} subtitle={registry.username}>
                {#snippet trailing()}
                  <DeleteButton onclick={() => void deleteRegistry(registry.host)} />
                {/snippet}
              </ListRow>
            {/each}
          </List>
        {/if}
        <HStack>
          <Button buttonStyle="neutral" icon={{ name: 'add' }} text={t('settings.docker.registry_add.title')} onclick={openRegistryModal} />
        </HStack>
      </VStack>
    </Field>
  </Form>
</Card>
