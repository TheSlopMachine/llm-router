<script lang="ts">
  import { Button, Divider, FloatingView, Menu, confirmAt, type IconName } from '@fuckyouryan/fui'
  import type { ViewMenuItem, ViewNode } from '$lib/types'
  import { getViewHost, isNode } from './host'

  let { node }: { node: ViewNode } = $props()

  const host = getViewHost()

  let anchor = $state<HTMLElement | undefined>(undefined)
  let open = $state(false)

  // Confirm dialogs anchor at the menu button: the item is gone once the menu closes.
  function choose(item: ViewMenuItem): void {
    const handle = item.on_click
    open = false
    if (!handle) return
    if (item.confirm && anchor) {
      confirmAt(anchor, { title: item.confirm, run: () => host.send(handle) })
      return
    }
    host.send(handle)
  }
</script>

<Button
  bind:element={anchor}
  buttonStyle="text"
  icon={node.icon ? { name: node.icon as IconName } : undefined}
  text={node.text}
  ariaLabel={node.tooltip ?? node.text ?? node.icon}
  title={node.tooltip ?? ''}
  disabled={node.disabled === true}
  onclick={() => {
    open = !open
  }}
/>

<FloatingView {open} {anchor} width="sm" role="menu" label={node.text ?? node.icon} onclose={() => (open = false)}>
  <Menu>
    {#each node.children ?? [] as item, index (index)}
      {#if isNode(item)}
        <Divider />
      {:else}
        <Button
          text={item.text}
          icon={item.icon ? { name: item.icon as IconName } : undefined}
          role={item.tint === 'danger' ? 'destructive' : undefined}
          onclick={() => choose(item)}
        />
      {/if}
    {/each}
  </Menu>
</FloatingView>
