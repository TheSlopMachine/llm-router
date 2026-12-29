<script lang="ts">
  // Renders a list of plugin view nodes (docs/PLUGIN-API.md "Widget catalog"). The session
  // state lives in PluginView; nodes read and write it through the view host context.
  import {
    Banner,
    Button,
    Card,
    Checkbox,
    Chip,
    ChoiceList,
    CodeBlock,
    CopyButton,
    Divider,
    Field,
    FilePicker,
    Grid,
    HStack,
    Icon,
    Image,
    Label,
    Picker,
    ProgressView,
    RelativeTime,
    ScrollView,
    SearchField,
    Section,
    Slider,
    Spacer,
    Stat,
    StatusDot,
    Text,
    TextField,
    Toggle,
    VStack,
    confirmAt,
    type HAlign,
    type IconName,
    type Spacing,
    type VAlign,
  } from '@fuckyouryan/fui'
  import { t, tx } from '$lib/i18n.svelte'
  import type { ViewNode } from '$lib/types'
  import { getViewHost, isNode, optionsOf, tintOf } from './host'
  import { acceptList } from './upload'
  import ViewNodes from './ViewNodes.svelte'
  import ViewMenu from './ViewMenu.svelte'
  import ViewQr from './ViewQr.svelte'
  import ViewTable from './ViewTable.svelte'
  import ViewTabs from './ViewTabs.svelte'

  let { nodes }: { nodes: ViewNode[] } = $props()

  const host = getViewHost()

  const spacings = ['none', 'tight', 'default', 'group', 'section']

  function spacingOf(value: string | undefined, fallback: Spacing): Spacing {
    return value !== undefined && spacings.includes(value) ? (value as Spacing) : fallback
  }

  function halignOf(value: string | undefined): HAlign {
    return value === 'start' || value === 'center' || value === 'end' ? value : 'stretch'
  }

  function valignOf(value: string | undefined): VAlign {
    return value === 'start' || value === 'end' || value === 'stretch' ? value : 'center'
  }

  function textOf(node: ViewNode): string {
    const bound = node.bind ? host.value(node.bind) : undefined
    if (typeof bound === 'string') return bound
    return typeof node.value === 'string' ? node.value : ''
  }

  function flagOf(node: ViewNode): boolean {
    return node.bind ? host.value(node.bind) === true : false
  }

  function numberOf(node: ViewNode): number {
    const bound = node.bind ? host.value(node.bind) : undefined
    if (typeof bound === 'number') return bound
    return typeof node.min === 'number' ? node.min : 0
  }

  function listOf(node: ViewNode): string[] {
    const bound = node.bind ? host.value(node.bind) : undefined
    return Array.isArray(bound) ? bound.filter((item): item is string => typeof item === 'string') : []
  }

  // Fields stay open while an action runs: edits made meanwhile travel with the next event.
  function disabledOf(node: ViewNode): boolean {
    return node.disabled === true
  }

  const statusTints: Record<string, 'success' | 'warning' | 'danger' | 'neutral' | 'accent'> = {
    healthy: 'success',
    warning: 'warning',
    error: 'danger',
    idle: 'neutral',
    busy: 'accent',
  }

  function click(node: ViewNode, event: MouseEvent): void {
    const handle = node.on_click
    if (!handle) return
    if (node.confirm) {
      confirmAt(event.currentTarget as HTMLElement, { title: node.confirm, run: () => host.send(handle) })
      return
    }
    host.send(handle)
  }

  function toggleOption(node: ViewNode, value: string, checked: boolean): void {
    const current = listOf(node)
    host.edit(node, checked ? [...current, value] : current.filter((item) => item !== value))
  }

  async function pickFile(node: ViewNode, files: File[]): Promise<void> {
    const file = files[0]
    if (!file) return
    const buffer = new Uint8Array(await file.arrayBuffer())
    let binary = ''
    for (const byte of buffer) binary += String.fromCharCode(byte)
    host.edit(node, { name: file.name, type: file.type, data: btoa(binary) })
  }

  let numberDrafts = $state<Record<string, string>>({})
  let numberErrors = $state<Record<string, string>>({})

  function numberFieldValue(node: ViewNode): string {
    const bind = node.bind
    if (bind && numberDrafts[bind] !== undefined) return numberDrafts[bind]
    return String(numberOf(node))
  }

  function changeNumber(node: ViewNode, value: string): void {
    const bind = node.bind
    const parsed = Number(value)
    const trimmed = value.trim()
    const invalid = trimmed === '' || !Number.isFinite(parsed)
    const minimum = typeof node.min === 'number' ? node.min : undefined
    const maximum = typeof node.max === 'number' ? node.max : undefined
    const outOfRange = !invalid && ((minimum !== undefined && parsed < minimum) || (maximum !== undefined && parsed > maximum))
    if (invalid || outOfRange) {
      if (!bind) return
      numberDrafts = { ...numberDrafts, [bind]: value }
      if (node.label) numberErrors = { ...numberErrors, [bind]: t('plugins.view.number.invalid.error') }
      return
    }
    if (bind) {
      const nextDrafts = { ...numberDrafts }
      delete nextDrafts[bind]
      numberDrafts = nextDrafts
      const nextErrors = { ...numberErrors }
      delete nextErrors[bind]
      numberErrors = nextErrors
    }
    host.edit(node, parsed)
  }

  function uploadHint(node: ViewNode): string {
    const accept = acceptList(node.accept)
    if (node.hint && accept) return `${node.hint} ${accept}`
    return node.hint ?? accept
  }

  function dateOf(at: unknown): Date {
    return new Date(typeof at === 'number' ? at * 1000 : 0)
  }

  function numberText(value: unknown): string {
    return typeof value === 'number' || typeof value === 'string' ? String(value) : ''
  }

  function childNodes(node: ViewNode): ViewNode[] {
    return (node.children ?? []).filter(isNode)
  }
</script>

{#snippet control(node: ViewNode, body: import('svelte').Snippet)}
  {#if node.label}
    <Field
      label={node.label}
      hint={node.type === 'upload' ? uploadHint(node) : node.hint}
      error={node.bind ? (numberErrors[node.bind] ?? '') : ''}
      required={node.required === true}
    >{@render body()}</Field>
  {:else}
    {@render body()}
  {/if}
{/snippet}

{#each nodes as node, index (node.key ?? `${node.type}-${index}`)}
  {#if node.visible !== false}
    {#if node.type === 'vstack'}
      <VStack spacing={spacingOf(node.gap, 'default')} halign={halignOf(node.align)} padding={spacingOf(node.padding, 'none')}>
        <ViewNodes nodes={childNodes(node)} />
      </VStack>
    {:else if node.type === 'hstack'}
      <HStack
        spacing={spacingOf(node.gap, 'default')}
        halign={node.justify === 'center' || node.justify === 'end' ? node.justify : 'start'}
        valign={valignOf(node.align)}
        wrap={node.wrap === true}
        padding={spacingOf(node.padding, 'none')}
      >
        <ViewNodes nodes={childNodes(node)} />
      </HStack>
    {:else if node.type === 'grid'}
      <Grid
        cols={typeof node.columns === 'number' ? node.columns : undefined}
        min={node.min === 'sm' || node.min === 'md' || node.min === 'lg' ? node.min : undefined}
        spacing={spacingOf(node.gap, 'default')}
      >
        <ViewNodes nodes={childNodes(node)} />
      </Grid>
    {:else if node.type === 'card'}
      <Card title={node.title} subtitle={node.subtitle}>
        <ViewNodes nodes={childNodes(node)} />
      </Card>
    {:else if node.type === 'section'}
      <Section title={node.title} subtitle={node.subtitle}>
        {#snippet actions()}
          <ViewNodes nodes={node.actions ?? []} />
        {/snippet}
        <ViewNodes nodes={childNodes(node)} />
      </Section>
    {:else if node.type === 'tabs'}
      <ViewTabs {node} />
    {:else if node.type === 'scroll'}
      <ScrollView maxHeight={typeof node.height === 'number' ? `${node.height}px` : node.height}>
        <ViewNodes nodes={childNodes(node)} />
      </ScrollView>
    {:else if node.type === 'divider'}
      <Divider />
    {:else if node.type === 'spacer'}
      <Spacer size={spacingOf(node.size, 'default')} grow={node.grow === true} />
    {:else if node.type === 'text'}
      {#if node.style === 'title'}
        <Text variant="section-title" text={node.text} />
      {:else if node.style === 'caption'}
        <Text variant="caption" text={node.text} />
      {:else if node.style === 'mono'}
        <Text mono text={node.text} />
      {:else if node.tint === 'neutral'}
        <Text foregroundStyle="secondary" text={node.text} />
      {:else}
        <Text tint={node.tint ? tintOf(node.tint) : undefined} text={node.text} />
      {/if}
    {:else if node.type === 'markdown'}
      {#await import('$lib/markdown') then markdown}
        <div class="markdown">{@html markdown.renderMarkdown(node.text ?? '')}</div>
      {/await}
    {:else if node.type === 'banner'}
      <Banner tint={node.tint ? tintOf(node.tint) : 'info'} text={node.title ? `${node.title}: ${node.text ?? ''}` : (node.text ?? '')} />
    {:else if node.type === 'badge'}
      <Chip text={node.text} tint={tintOf(node.tint)} icon={node.icon as IconName | undefined} size="sm" />
    {:else if node.type === 'status'}
      <HStack spacing="tight" valign="center">
        <StatusDot tint={statusTints[typeof node.value === 'string' ? node.value : 'idle'] ?? 'neutral'} />
        <Text text={node.text} />
      </HStack>
    {:else if node.type === 'icon'}
      <Icon name={node.text as IconName} tint={node.tint ? tintOf(node.tint) : undefined} />
    {:else if node.type === 'image' && node.src}
      <Image src={node.src} alt={node.alt} width={node.width} height={node.height} />
    {:else if node.type === 'code'}
      {#snippet code()}
        <CodeBlock text={node.text ?? ''} lang={node.language} />
      {/snippet}
      {@render control(node, code)}
    {:else if node.type === 'link' && node.url}
      {#if node.style === 'button'}
        <Button buttonStyle="neutral" href={node.url} external={node.external !== false} text={node.text ?? node.url} />
      {:else}
        <a href={node.url} target={node.external === false ? undefined : '_blank'} rel="noopener noreferrer">
          <Text tint="accent" text={node.text ?? node.url} />
        </a>
      {/if}
    {:else if node.type === 'progress' || node.type === 'meter'}
      {@const maximum = typeof node.max === 'number' && node.max > 0 ? node.max : node.type === 'meter' ? 100 : 1}
      {#if typeof node.value === 'number'}
        <VStack spacing="tight">
          {#if node.label || node.text}
            <HStack spacing="tight">
              <Text variant="caption" text={node.label ?? node.text} />
              <Spacer grow />
              <Text variant="caption" text={`${numberText(node.value)} / ${maximum}`} />
            </HStack>
          {/if}
          <ProgressView value={node.value / maximum} tint={node.tint === 'success' || node.tint === 'warning' || node.tint === 'danger' ? node.tint : 'accent'} />
        </VStack>
      {:else if node.text}
        <!-- a line of the form it waits with, not a stand-in for missing content -->
        <HStack spacing="tight" valign="center" role="status">
          <Icon name="progress_activity" spin foregroundStyle="secondary" />
          <Text foregroundStyle="secondary" text={node.text} />
        </HStack>
      {:else}
        <ProgressView />
      {/if}
    {:else if node.type === 'stat'}
      <Stat label={node.label ?? ''} value={`${numberText(node.value)}${node.unit ? ` ${node.unit}` : ''}`} hint={node.trend} />
    {:else if node.type === 'time'}
      {#if node.style === 'date' || node.style === 'datetime'}
        <Text text={node.style === 'date' ? dateOf(node.at).toLocaleDateString() : dateOf(node.at).toLocaleString()} />
      {:else}
        <Text><RelativeTime date={dateOf(node.at)} /></Text>
      {/if}
    {:else if node.type === 'qr'}
      <ViewQr value={numberText(node.value)} size={typeof node.size === 'number' ? node.size : 192} />
    {:else if node.type === 'copy'}
      <CopyButton text={numberText(node.value)} />
    {:else if node.type === 'input' || node.type === 'secret'}
      {#snippet field()}
        <TextField
          value={textOf(node)}
          secure={node.type === 'secret'}
          type={node.kind === 'email' || node.kind === 'url' ? node.kind : undefined}
          maxRows={node.multiline ? (typeof node.rows === 'number' ? node.rows : 6) : 1}
          minRows={node.multiline ? (typeof node.rows === 'number' ? node.rows : 3) : 1}
          placeholder={node.placeholder}
          required={node.required === true}
          disabled={disabledOf(node)}
          onchange={(value) => host.edit(node, value)}
        />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'number'}
      {#snippet field()}
        <HStack spacing="tight" valign="center">
          <TextField
            type="number"
            value={numberFieldValue(node)}
            disabled={disabledOf(node)}
            onchange={(value) => changeNumber(node, value)}
          />
          {#if node.unit}
            <Text foregroundStyle="secondary" text={node.unit} />
          {/if}
        </HStack>
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'date'}
      {#snippet field()}
        <TextField type="date" value={textOf(node)} disabled={disabledOf(node)} onchange={(value) => host.edit(node, value)} />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'search'}
      {#snippet field()}
        <SearchField
          bind:value={() => textOf(node), (value) => host.edit(node, value, true)}
          placeholder={node.placeholder}
          disabled={disabledOf(node)}
        />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'select' || node.type === 'segmented'}
      {#snippet field()}
        <Picker
          value={textOf(node)}
          options={optionsOf(node)}
          pickerStyle={node.type === 'segmented' ? 'segmented' : 'menu'}
          searchable={node.searchable === true}
          placeholder={node.placeholder}
          disabled={disabledOf(node)}
          onchange={(value) => host.edit(node, value)}
        />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'radio'}
      {#snippet field()}
        <ChoiceList
          value={textOf(node)}
          options={optionsOf(node).map((option) => ({ value: option.value, title: option.label }))}
          disabled={disabledOf(node)}
          onchange={(value) => host.edit(node, value)}
        />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'multiselect'}
      {#snippet field()}
        {@const chosen = listOf(node)}
        <VStack>
          {#each optionsOf(node) as option (option.value)}
            <Checkbox
              label={option.label}
              checked={chosen.includes(option.value)}
              disabled={disabledOf(node) ||
                (!chosen.includes(option.value) && typeof node.max === 'number' && chosen.length >= node.max)}
              onchange={(checked) => toggleOption(node, option.value, checked)}
            />
          {/each}
        </VStack>
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'file'}
      {#snippet field()}
        <FilePicker accept={Array.isArray(node.accept) ? node.accept.join(',') : (node.accept ?? '')} disabled={disabledOf(node)} onpick={(files) => void pickFile(node, files)} />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'upload'}
      {#snippet field()}
        <VStack spacing="tight">
          <FilePicker
            accept={acceptList(node.accept)}
            multiple={node.multiple === true}
            label={node.multiple === true ? t('fui.choose_files') : t('fui.choose_file')}
            buttonText={node.multiple === true ? t('fui.choose_files') : t('fui.choose_file')}
            disabled={disabledOf(node) || host.uploadBusy}
            onpick={(files) => void host.startUpload(node, files)}
          />
          {#if host.uploadBusy}
            <ProgressView
              value={host.uploadRatio}
              label={tx('plugins.view.upload.progress', { name: host.uploadName, percent: Math.round(host.uploadRatio * 100) })}
            />
            <Button buttonStyle="text" text={t('common.actions.cancel')} onclick={() => host.cancelUpload()} />
          {/if}
        </VStack>
      {/snippet}
      {#if node.label}
        {@render control(node, field)}
      {:else}
        {@render field()}
        {#if acceptList(node.accept)}
          <Text variant="caption" text={acceptList(node.accept)} />
        {/if}
      {/if}
    {:else if node.type === 'switch'}
      <Toggle label={node.label ?? ''} checked={flagOf(node)} disabled={disabledOf(node)} onchange={(value) => host.edit(node, value)} />
    {:else if node.type === 'checkbox'}
      <Checkbox label={node.label ?? ''} checked={flagOf(node)} disabled={disabledOf(node)} onchange={(value) => host.edit(node, value)} />
    {:else if node.type === 'slider'}
      {#snippet field()}
        <Slider
          value={numberOf(node)}
          min={typeof node.min === 'number' ? node.min : 0}
          max={typeof node.max === 'number' ? node.max : 100}
          step={node.step ?? 1}
          disabled={disabledOf(node)}
          onchange={(value) => host.edit(node, value)}
        />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'button'}
      <Button
        buttonStyle={node.style === 'primary' ? 'prominent' : node.style === 'plain' ? 'text' : 'neutral'}
        role={node.tint === 'danger' ? 'destructive' : undefined}
        icon={node.icon ? { name: node.icon as IconName } : undefined}
        loading={node.busy === true && host.busy && host.busyHandle === node.on_click}
        disabled={host.busy || disabledOf(node)}
        onclick={(event) => click(node, event)}
      >
        {node.text ?? ''}
      </Button>
    {:else if node.type === 'menu'}
      <ViewMenu {node} />
    {:else if node.type === 'table' || node.type === 'list'}
      <ViewTable {node} />
    {/if}
  {/if}
{/each}

<style>
  .markdown :global(p) {
    margin: 0;
  }
</style>
