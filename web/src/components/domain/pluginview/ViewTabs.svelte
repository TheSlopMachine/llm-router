<script lang="ts">
  import { Picker, VStack } from '@fuckyouryan/fui'
  import type { ViewNode } from '$lib/types'
  import { getViewHost, isNode } from './host'
  import ViewNodes from './ViewNodes.svelte'

  let { node }: { node: ViewNode } = $props()

  const host = getViewHost()

  const tabs = $derived((node.children ?? []).filter(isNode).filter((child) => child.type === 'tab'))

  // Without bind the selection is local to the browser.
  let localTitle = $state('')

  const selected = $derived.by(() => {
    const bound = node.bind ? host.value(node.bind) : localTitle
    const title = typeof bound === 'string' ? bound : ''
    return tabs.find((tab) => tab.title === title) ?? tabs[0]
  })

  function select(title: string): void {
    if (node.bind) {
      host.edit(node, title)
      return
    }
    localTitle = title
  }
</script>

<VStack spacing="default">
  <Picker
    pickerStyle="segmented"
    value={selected?.title ?? ''}
    options={tabs.map((tab) => ({
      value: tab.title ?? '',
      label: tab.title ?? '',
      badge: tab.badge,
    }))}
    disabled={node.disabled === true}
    onchange={select}
  />
  {#if selected}
    <ViewNodes nodes={(selected.children ?? []).filter(isNode)} />
  {/if}
</VStack>
