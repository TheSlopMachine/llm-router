<script lang="ts">
  // Explains why a Docker-backed plugin cannot install until a Docker host is configured.
  import { HStack, Icon, ModalChrome, Text, VStack, squircle, tintWash } from '@fuckyouryan/fui'
  import { t, tx } from '$lib/i18n.svelte'

  let {
    pluginName,
    onSetup,
    closeModal,
  }: {
    pluginName: string
    onSetup: () => void
    closeModal: () => void
  } = $props()

  function setup(): void {
    closeModal()
    onSetup()
  }
</script>

<ModalChrome
  buttons={[
    { label: t('common.actions.cancel'), buttonStyle: 'neutral', onclick: closeModal },
    { label: t('plugins.docker.required.setup'), buttonStyle: 'prominent', onclick: setup },
  ]}
/>

<HStack spacing="group" valign="center">
  <span class="docker-badge" style:background={tintWash('warning')} {@attach squircle()} aria-hidden="true">
    <Icon name="deployed_code" size="xl" tint="warning" />
  </span>
  <VStack spacing="tight">
    <Text weight="medium" size="md">{tx('plugins.docker.required.heading', { name: pluginName })}</Text>
    <Text size="sm" foregroundStyle="secondary">{t('plugins.docker.required.hint')}</Text>
  </VStack>
</HStack>

<style>
  .docker-badge {
    display: grid;
    place-items: center;
    flex-shrink: 0;
    width: 44px;
    height: 44px;
    border-radius: var(--fui-radius-md);
  }
</style>
