<script lang="ts">
  import { onMount } from 'svelte'
  import { Banner, Button, Card, Chip, Field, Form, FormRow, HStack, Picker, Table, Text, TextField, VStack, modal, reveal, toast, type TableColumn, DeleteButton } from '@fuckyouryan/fui'
  import DockerWizard from '../../components/domain/DockerWizard.svelte'
  import RegistryLoginModal from './RegistryLoginModal.svelte'
  import { api } from '$lib/api'
  import { openFormModal } from '$lib/modal-helpers'
  import { t, tx } from '$lib/i18n.svelte'
  import { errorCode, getErrorMessage } from '$lib/errors'
  import { stageHint } from '$lib/docker'
  import type { DockerConnection, DockerConnectionTest, DockerRegistry, DockerStage } from '$lib/types'

  let connection = $state<DockerConnection | null>(null)
  let test = $state<DockerConnectionTest | null>(null)
  let testError = $state('')
  let testStage = $state<DockerStage | undefined>(undefined)
  let testing = $state(false)
  let error = $state('')
  /** the change to offer again with the objects left on the old host, after their removal failed */
  let cleanupRetry = $state<'disconnect' | 'save' | ''>('')

  let namespace = $state('')
  let dialMode = $state('auto')
  let gatewayImage = $state('')
  /** the connection change in flight: every control that changes the connection waits for it */
  let pending = $state<'disconnect' | 'save' | ''>('')

  let registries = $state<DockerRegistry[]>([])

  let configured = $derived(!!connection?.endpoint)

  const registryColumns: TableColumn[] = [
    { key: 'host', title: t('settings.docker.registry_host.label'), width: '1fr', priority: 1 },
    { key: 'username', title: t('settings.docker.registry_username.label'), width: '1fr', priority: 2 },
    { key: 'actions', title: t('common.labels.actions'), width: 'auto', align: 'right', priority: 1 },
  ]

  onMount(async () => {
    try {
      const [stored, logins] = await Promise.all([api.docker.connection(), api.docker.registries()])
      applyConnection(stored)
      registries = logins
      if (stored.endpoint) await runTest()
    } catch (e) {
      error = getErrorMessage(e)
    }
  })

  function applyConnection(stored: DockerConnection): void {
    connection = stored
    namespace = stored.namespace
    dialMode = stored.dial_mode
    gatewayImage = stored.gateway_image
  }

  async function reload(): Promise<void> {
    applyConnection(await api.docker.connection())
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

  function update(endpoint: string, clearSecrets: boolean) {
    const keep = clearSecrets ? '' : null
    return {
      endpoint,
      namespace,
      dial_mode: dialMode,
      gateway_image: gatewayImage,
      ssh_host_key: clearSecrets ? '' : connection?.ssh_host_key ?? '',
      wsl_distribution: clearSecrets ? '' : connection?.wsl_distribution ?? '',
      ssh_private_key: keep,
      ssh_passphrase: keep,
      tls_ca: keep,
      tls_certificate: keep,
      tls_key: keep,
    }
  }

  function fail(e: unknown, retry: 'disconnect' | 'save'): void {
    error = getErrorMessage(e)
    cleanupRetry = errorCode(e) === 'docker_cleanup_failed' ? retry : ''
  }

  async function disconnect(leaveHostObjects = false): Promise<void> {
    if (pending) return
    if (!leaveHostObjects) {
      const confirmed = await modal.confirm({
        title: t('settings.docker.disconnect.action'),
        message: t('settings.docker.disconnect.hint'),
        confirmText: t('settings.docker.disconnect.action'),
        confirmRole: 'destructive',
      })
      if (!confirmed || pending) return
    }
    pending = 'disconnect'
    error = ''
    cleanupRetry = ''
    try {
      applyConnection(await api.docker.saveConnection(update('', true), leaveHostObjects))
      test = null
      testError = ''
    } catch (e) {
      fail(e, 'disconnect')
    } finally {
      pending = ''
    }
  }

  async function saveAdvanced(leaveHostObjects = false): Promise<void> {
    if (pending) return
    if (configured && connection && namespace !== connection.namespace && !leaveHostObjects) {
      const confirmed = await modal.confirm({
        title: t('settings.docker.namespace.label'),
        message: tx('settings.docker.leave_host.hint', { endpoint: connection.endpoint }),
        confirmText: t('common.actions.save'),
        confirmRole: 'destructive',
      })
      if (!confirmed || pending) return
    }
    pending = 'save'
    error = ''
    cleanupRetry = ''
    try {
      applyConnection(await api.docker.saveConnection(update(connection?.endpoint ?? '', false), leaveHostObjects))
      toast.success(t('settings.saved'))
      if (configured) await runTest()
    } catch (e) {
      fail(e, 'save')
    } finally {
      pending = ''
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

{#snippet saveAdvancedAction()}
  <Button buttonStyle="neutral" onclick={() => void saveAdvanced()} disabled={!!pending} loading={pending === 'save'}>{t('common.actions.save')}</Button>
{/snippet}

{#snippet addRegistryAction()}
  <Button buttonStyle="neutral" icon={{ name: 'add' }} onclick={openRegistryModal}>{t('common.actions.add')}</Button>
{/snippet}

<Card title={t('settings.docker.title')}>
  {#if error}
    <Banner tint="danger" text={error} />
  {/if}
  {#if cleanupRetry}
    <div transition:reveal>
      <HStack valign="center" wrap>
        <Text grow size="sm" foregroundStyle="secondary">{t('settings.docker.leave_objects.hint')}</Text>
        {#if cleanupRetry === 'disconnect'}
          <Button buttonStyle="text" role="destructive" onclick={() => void disconnect(true)} disabled={!!pending} loading={pending === 'disconnect'}>{t('settings.docker.disconnect_anyway.action')}</Button>
        {:else}
          <Button buttonStyle="text" role="destructive" onclick={() => void saveAdvanced(true)} disabled={!!pending} loading={pending === 'save'}>{t('settings.docker.save_anyway.action')}</Button>
        {/if}
      </HStack>
    </div>
  {/if}

  {#if !configured}
    <HStack valign="center" wrap>
      <Text grow foregroundStyle="secondary">{t('settings.docker.unconfigured.status')}</Text>
      <Button buttonStyle="prominent" icon={{ name: 'add' }} onclick={openWizard} disabled={!!pending}>{t('settings.docker.setup.action')}</Button>
    </HStack>
  {:else if connection}
    <VStack>
      <VStack spacing="tight">
        <HStack valign="center" wrap>
          <Text weight="medium" grow lineLimit={1}>{connection.endpoint}</Text>
          {#if testing}
            <Chip text={t('settings.docker.testing.status')} size="sm" tint="warning" />
          {:else if test}
            <Chip text={t('settings.docker.connected.status')} size="sm" tint="success" />
          {:else if testError}
            <Chip text={t('settings.docker.failed.status')} size="sm" tint="danger" />
          {/if}
          <Button buttonStyle="text" size="sm" icon={{ name: 'refresh' }} ariaLabel={t('settings.docker.test.action')} title={t('settings.docker.test.action')} onclick={() => void runTest()} disabled={testing || !!pending} />
        </HStack>
        {#if test}
          <Text size="sm" foregroundStyle="secondary">{tx('settings.docker.test.status', { version: test.server_version, mode: test.dial_mode })} · {test.operating_system} · {test.architecture}{test.gpu ? ` · ${t('settings.docker.gpu_available.status')}` : ''}{test.transparent_proxy ? ` · ${t('settings.docker.transparent_proxy.status')}` : ''}</Text>
        {/if}
        {#if connection.wsl_distribution}
          <Text size="sm" foregroundStyle="secondary">{tx('settings.docker.wsl_keeper.status', { distribution: connection.wsl_distribution })}</Text>
        {/if}
        {#if connection.ssh_host_key_fingerprint}
          <Text size="sm" foregroundStyle="secondary">{connection.ssh_host_key_fingerprint}</Text>
        {/if}
        {#if testError}
          <Banner tint="danger" text={testError} />
          {#if testStage}
            <Text size="sm">{stageHint(testStage)}</Text>
          {/if}
        {/if}
      </VStack>
      <HStack halign="end">
        <Button buttonStyle="text" role="destructive" onclick={() => void disconnect()} disabled={!!pending} loading={pending === 'disconnect'}>{t('settings.docker.disconnect.action')}</Button>
        <Button buttonStyle="neutral" icon={{ name: 'edit' }} onclick={openWizard} disabled={!!pending}>{t('settings.docker.change.action')}</Button>
      </HStack>
    </VStack>
  {/if}

  <Card collapsible open={false} title={t('settings.docker.advanced.title')} footer={saveAdvancedAction}>
    <Form>
      <FormRow>
        <Field label={t('settings.docker.dial_mode.label')}>
          <Picker
            bind:value={dialMode}
            options={[
              { value: 'auto', label: t('settings.docker.dial_mode.auto') },
              { value: 'route', label: t('settings.docker.dial_mode.route') },
              { value: 'relay', label: t('settings.docker.dial_mode.relay') },
            ]}
            ariaLabel={t('settings.docker.dial_mode.label')}
          />
        </Field>
        <Field label={t('settings.docker.namespace.label')}>
          <TextField bind:value={namespace} autocomplete="off" />
        </Field>
        <Field label={t('settings.docker.gateway_image.label')}>
          <TextField bind:value={gatewayImage} placeholder={t('settings.docker.gateway_image.placeholder')} autocomplete="off" />
        </Field>
      </FormRow>
    </Form>
  </Card>

  <Card collapsible open={false} title={t('settings.docker.registries.title')} footer={addRegistryAction}>
    {#if registries.length > 0}
      <Table columns={registryColumns} rows={registries} rowKey={(registry) => registry.host}>
        {#snippet cell({ column, row })}
          {#if column.key === 'host'}
            <Text variant="value">{row.host}</Text>
          {:else if column.key === 'username'}
            <Text size="sm">{row.username}</Text>
          {:else}
            <HStack halign="end">
              <DeleteButton onclick={() => void deleteRegistry(row.host)} />
            </HStack>
          {/if}
        {/snippet}
      </Table>
    {/if}
  </Card>
</Card>
