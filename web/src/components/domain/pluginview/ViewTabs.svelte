<script lang="ts">
  import { Picker, VStack } from '@fuckyouryan/fui'
  import type { ViewNode } from '$lib/types'
  import { getViewHost, isNode, treeHasGrow } from './host'
  import ViewNodes from './ViewNodes.svelte'

  let { node, allowGrow = false }: { node: ViewNode; allowGrow?: boolean } = $props()

  const host = getViewHost()

  const tabs = $derived(
    (node.children ?? []).filter(isNode).filter((child) => child.type === 'tab' && child.visible !== false),
  )

  // Without bind the selection is local to the browser.
  let localValue = $state('')

  function tabKey(tab: ViewNode): string {
    return typeof tab.key === 'string' ? tab.key : ''
  }

  function tabTitle(tab: ViewNode): string {
    return tab.title ?? ''
  }

  function boundValue(): string {
    const bound = node.bind ? host.value(node.bind) : localValue
    return typeof bound === 'string' ? bound : ''
  }

  // Prefer keys when any tab has one, unless the current bind is a title that
  // no key matches. Existing plugins keep binding titles.
  const useKeys = $derived.by(() => {
    if (!tabs.some((tab) => tabKey(tab) !== '')) return false
    const bound = boundValue()
    if (bound !== '' && tabs.some((tab) => tabTitle(tab) === bound) && !tabs.some((tab) => tabKey(tab) === bound)) {
      return false
    }
    return true
  })

  function optionValue(tab: ViewNode): string {
    return useKeys && tabKey(tab) !== '' ? tabKey(tab) : tabTitle(tab)
  }

  const selected = $derived.by(() => {
    const bound = boundValue()
    if (bound === '') return tabs[0]
    return tabs.find((tab) => tabKey(tab) === bound || tabTitle(tab) === bound) ?? tabs[0]
  })
  const selectedChildren = $derived(selected ? (selected.children ?? []).filter(isNode) : [])
  const grow = $derived(allowGrow && (node.grow === true || treeHasGrow(selectedChildren)))

  function select(value: string): void {
    if (node.bind) {
      host.edit(node, value)
      return
    }
    localValue = value
  }
</script>

{#if tabs.length > 0}
  <VStack spacing="default" {grow} title={node.tooltip}>
    <Picker
      pickerStyle="segmented"
      value={selected ? optionValue(selected) : ''}
      options={tabs.map((tab) => ({
        value: optionValue(tab),
        label: tabTitle(tab),
        badge: tab.badge,
        disabled: tab.disabled === true,
      }))}
      disabled={node.disabled === true}
      onchange={select}
    />
    {#if selected}
      <ViewNodes nodes={selectedChildren} allowGrow={grow} />
    {/if}
  </VStack>
{/if}
