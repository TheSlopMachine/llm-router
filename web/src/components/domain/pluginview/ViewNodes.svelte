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
    Form,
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
  import { getViewHost, isNode, optionsOf, tintOf, treeHasGrow } from './host'
  import { getNumberFieldDrafts, hasNumberFieldDrafts, NumberFieldDrafts, setNumberFieldDrafts } from './drafts.svelte'
  import { acceptList } from './upload'
  import ModalitiesFlow from '../ModalitiesFlow.svelte'
  import ViewNodes from './ViewNodes.svelte'
  import ViewMenu from './ViewMenu.svelte'
  import ViewQr from './ViewQr.svelte'
  import ViewTable from './ViewTable.svelte'
  import ViewTabs from './ViewTabs.svelte'

  let { nodes, bareLabels = false, allowGrow = false }: { nodes: ViewNode[]; bareLabels?: boolean; allowGrow?: boolean } = $props()

  const host = getViewHost()
  const numberDrafts = numberFieldDrafts()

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

  function numberFieldDrafts(): NumberFieldDrafts {
    if (hasNumberFieldDrafts()) return getNumberFieldDrafts()
    const created = new NumberFieldDrafts()
    setNumberFieldDrafts(created)
    return created
  }

  // Widgets that wrap a label in Field, so the label sits above the control.
  const labelledFieldTypes = new Set([
    'input', 'secret', 'number', 'date', 'search', 'select', 'segmented',
    'radio', 'multiselect', 'file', 'upload', 'slider', 'code',
  ])

  const layoutTypes = new Set([
    'vstack', 'hstack', 'form', 'grid', 'card', 'section', 'tabs', 'scroll', 'table', 'list',
  ])

  function isLabelledField(node: ViewNode): boolean {
    return Boolean(node.label) && labelledFieldTypes.has(node.type)
  }

  function visibleChildren(node: ViewNode): ViewNode[] {
    return childNodes(node).filter((child) => child.visible !== false)
  }

  // A labelled Field is taller than its control. Native forms put the label
  // above the whole row so a sibling button lines up with the input.
  function liftedField(node: ViewNode): ViewNode | null {
    if (node.align) return null
    const kids = visibleChildren(node)
    const labelled = kids.filter(isLabelledField)
    if (labelled.length !== 1 || kids.length < 2) return null
    if (!kids.every((child) => child === labelled[0] || !layoutTypes.has(child.type))) return null
    return labelled[0]
  }

  function hstackValign(node: ViewNode): VAlign {
    if (node.align) return valignOf(node.align)
    return visibleChildren(node).some(isLabelledField) ? 'end' : 'center'
  }

  function fieldHint(node: ViewNode): string {
    if (node.type === 'upload') return uploadHint(node) ?? ''
    return node.hint ?? ''
  }

  function fieldError(node: ViewNode): string {
    return node.bind ? (numberDrafts.errors[node.bind] ?? '') : ''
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

  function numberFieldValue(node: ViewNode): string {
    const bind = node.bind
    if (bind && numberDrafts.values[bind] !== undefined) return numberDrafts.values[bind]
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
      numberDrafts.values = { ...numberDrafts.values, [bind]: value }
      if (node.label) numberDrafts.errors = { ...numberDrafts.errors, [bind]: t('plugins.view.number.invalid.error') }
      return
    }
    if (bind) {
      const nextDrafts = { ...numberDrafts.values }
      delete nextDrafts[bind]
      numberDrafts.values = nextDrafts
      const nextErrors = { ...numberDrafts.errors }
      delete nextErrors[bind]
      numberDrafts.errors = nextErrors
    }
    host.edit(node, parsed)
  }

  function uploadHint(node: ViewNode): string {
    return node.hint ?? acceptList(node.accept)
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
  {#if node.label && !bareLabels}
    <Field
      label={node.label}
      hint={fieldHint(node)}
      error={fieldError(node)}
      required={node.required === true}
    >{@render body()}</Field>
  {:else}
    {@render body()}
  {/if}
{/snippet}

{#each nodes as node, index (node.key ?? `${node.type}-${index}`)}
  {#if node.visible !== false && node.type !== 'modal' && node.type !== 'header'}
    <div class="tip" title={node.tooltip}>
    {#if node.type === 'vstack'}
      {@const kids = childNodes(node)}
      {@const grow = allowGrow && (node.grow === true || treeHasGrow(kids))}
      <VStack spacing={spacingOf(node.gap, 'default')} halign={halignOf(node.align)} padding={spacingOf(node.padding, 'none')} {grow}>
        <ViewNodes nodes={kids} allowGrow={grow} />
      </VStack>
    {:else if node.type === 'hstack'}
      {@const lift = liftedField(node)}
      {#if lift}
        <Field
          label={lift.label ?? ''}
          hint={fieldHint(lift)}
          error={fieldError(lift)}
          required={lift.required === true}
        >
          <HStack
            spacing={spacingOf(node.gap, 'default')}
            valign="center"
            wrap={node.wrap === true}
            padding={spacingOf(node.padding, 'none')}
          >
            <ViewNodes nodes={childNodes(node)} bareLabels />
          </HStack>
        </Field>
      {:else}
        <HStack
          spacing={spacingOf(node.gap, 'default')}
          valign={hstackValign(node)}
          wrap={node.wrap === true}
          padding={spacingOf(node.padding, 'none')}
        >
          <ViewNodes nodes={childNodes(node)} />
        </HStack>
      {/if}
    {:else if node.type === 'form'}
      <Form>
        <ViewNodes nodes={childNodes(node)} />
      </Form>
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
      {@const kids = childNodes(node)}
      {@const grow = allowGrow && (node.grow === true || treeHasGrow(kids))}
      <Section title={node.title} subtitle={node.subtitle} {grow} minHeight={grow ? 'var(--app-section-min-h)' : undefined}>
        {#snippet actions()}
          <ViewNodes nodes={node.actions ?? []} />
        {/snippet}
        <ViewNodes nodes={kids} allowGrow={grow} />
      </Section>
    {:else if node.type === 'tabs'}
      <ViewTabs {node} {allowGrow} />
    {:else if node.type === 'scroll'}
      <ScrollView grow={false} maxHeight={typeof node.height === 'number' ? `${node.height}px` : node.height}>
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
      <Chip text={node.text ?? ''} tint={tintOf(node.tint)} icon={node.icon as IconName | undefined} title={node.tooltip} size="sm" />
    {:else if node.type === 'modalities'}
      {#if (node.input?.length ?? 0) > 0 || (node.output?.length ?? 0) > 0}
        <ModalitiesFlow modalities={{ input: node.input, output: node.output }} size="sm" />
      {:else}
        <Text size="sm" foregroundStyle="tertiary">—</Text>
      {/if}
    {:else if node.type === 'status'}
      {@const statusTint = statusTints[typeof node.value === 'string' ? node.value : 'idle'] ?? 'neutral'}
      {#if statusTint === 'neutral'}
        <Text foregroundStyle="secondary" text={node.text} />
      {:else}
        <Text tint={statusTint} text={node.text} />
      {/if}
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
            step={node.step}
            grow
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
          grow={node.grow === true}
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
          options={optionsOf(node).map((option) => ({ value: option.value, title: option.label, hint: option.hint, disabled: option.disabled }))}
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
      {@const dropzone = node.style === 'dropzone'}
      {@const defaultLabel = node.multiple === true ? t('fui.choose_files') : t('fui.choose_file')}
      {#snippet field()}
        <VStack spacing="tight">
          <FilePicker
            variant={dropzone ? 'dropzone' : 'button'}
            icon="upload_file"
            accept={acceptList(node.accept)}
            multiple={node.multiple === true}
            label={dropzone ? (node.placeholder ?? defaultLabel) : defaultLabel}
            buttonText={defaultLabel}
            disabled={disabledOf(node) || host.uploadBusy}
            onpick={(files) => void host.startUpload(node, files)}
          />
          {#if host.uploadBusy}
            <ProgressView
              value={host.uploadRatio}
              label={tx('plugins.view.upload.progress', { name: host.uploadName, percent: Math.round(host.uploadRatio * 100) })}
            />
            {#if !host.inModal}
              <Button buttonStyle="text" text={t('common.actions.cancel')} onclick={() => host.cancelUpload()} />
            {/if}
          {/if}
        </VStack>
      {/snippet}
      {#if node.label}
        {@render control(node, field)}
      {:else}
        {@render field()}
        {#if fieldHint(node)}
          <Text variant="caption" text={fieldHint(node)} />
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
        icon={node.icon ? { name: node.icon as IconName, filled: node.filled === true } : undefined}
        text={node.text}
        title={node.tooltip ?? ''}
        ariaLabel={node.tooltip || node.text || undefined}
        loading={node.busy === true && host.busy && host.busyHandle === node.on_click}
        disabled={disabledOf(node) || (host.busy && host.busyHandle === node.on_click)}
        onclick={(event) => click(node, event)}
      />
    {:else if node.type === 'menu'}
      <ViewMenu {node} />
    {:else if node.type === 'table' || node.type === 'list'}
      <ViewTable {node} {allowGrow} />
    {/if}
    </div>
  {/if}
{/each}

<style>
  .markdown :global(p) {
    margin: 0;
  }

  .tip {
    display: contents;
  }

  /* display: contents hides children from a parent column stack's > * rule,
     so keep wrapped items at their content height at zero specificity. */
  :global(:where(.stk:not(.stk-h), .section, .tab-panel, .content) > :where(.tip) > *) {
    flex-shrink: 0;
  }
</style>
