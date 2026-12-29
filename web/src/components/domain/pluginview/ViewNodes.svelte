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
    toast,
    type HAlign,
    type IconName,
    type Spacing,
    type VAlign,
  } from '@fuckyouryan/fui'
  import { t, tx } from '$lib/i18n.svelte'
  import type { ViewNode } from '$lib/types'
  import { getViewHost, isNode, optionsOf, safeImageUrl, safeLinkUrl, tintOf, treeHasGrow } from './host'
  import { getNumberFieldDrafts, hasNumberFieldDrafts, NumberFieldDrafts, setNumberFieldDrafts, type NumberFieldDraft } from './drafts.svelte'
  import { acceptList, acceptsFile, parseSize } from './upload'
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

  const nonVisualTypes = new Set(['modal', 'header', 'interval', 'timeout', 'subscribe'])
  const maxInlineFileBytes = 1024 * 1024

  function fieldHint(node: ViewNode): string {
    if (node.type === 'upload') return uploadHint(node) ?? ''
    return node.hint ?? ''
  }

  function activeNumberDraft(node: ViewNode): NumberFieldDraft | null {
    const bind = node.bind
    if (!bind) return null
    const draft = numberDrafts.entries[bind]
    if (!draft || draft.baseValue !== numberOf(node)) return null
    return draft
  }

  function fieldError(node: ViewNode): string {
    return activeNumberDraft(node)?.error ?? ''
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
    if (typeof bound === 'number' && Number.isFinite(bound)) return bound
    return typeof node.min === 'number' && Number.isFinite(node.min) ? node.min : 0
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
    const accept = acceptList(node.accept)
    if (accept && !acceptsFile(accept, file)) {
      toast.error(t('plugins.view.upload.not_allowed.error'))
      return
    }
    const maximum = Math.min(parseSize(node.max_size) ?? maxInlineFileBytes, maxInlineFileBytes)
    if (file.size > maximum) {
      toast.error(tx('plugins.view.upload.too_large.error', { size: String(node.max_size ?? '1MiB') }))
      return
    }
    const buffer = new Uint8Array(await file.arrayBuffer())
    let binary = ''
    for (const byte of buffer) binary += String.fromCharCode(byte)
    host.edit(node, { name: file.name, type: file.type, data: btoa(binary) })
  }

  function numberFieldValue(node: ViewNode): string {
    const draft = activeNumberDraft(node)
    if (draft) return draft.value
    return String(numberOf(node))
  }

  function changeNumber(node: ViewNode, value: string): void {
    const bind = node.bind
    const parsed = Number(value)
    const trimmed = value.trim()
    const invalid = trimmed === '' || !Number.isFinite(parsed)
    const minimum = typeof node.min === 'number' && Number.isFinite(node.min) ? node.min : undefined
    const maximum = typeof node.max === 'number' && Number.isFinite(node.max) ? node.max : undefined
    const outOfRange = !invalid && ((minimum !== undefined && parsed < minimum) || (maximum !== undefined && parsed > maximum))
    if (invalid || outOfRange) {
      if (!bind) return
      numberDrafts.entries = {
        ...numberDrafts.entries,
        [bind]: { value, error: t('plugins.view.number.invalid.error'), baseValue: numberOf(node) },
      }
      return
    }
    if (bind && bind in numberDrafts.entries) {
      const nextEntries = { ...numberDrafts.entries }
      delete nextEntries[bind]
      numberDrafts.entries = nextEntries
    }
    host.edit(node, parsed)
  }

  function uploadHint(node: ViewNode): string {
    return node.hint ?? acceptList(node.accept)
  }

  function dateOf(at: unknown): Date {
    return new Date(typeof at === 'number' && Number.isFinite(at) ? at * 1000 : 0)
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
      title={node.tooltip}
    >{@render body()}</Field>
  {:else}
    {@render body()}
  {/if}
{/snippet}

{#each nodes as node, index (node.key ?? `${node.type}-${index}`)}
  {#if node.visible !== false && !nonVisualTypes.has(node.type)}
    {#if node.type === 'vstack'}
      {@const kids = childNodes(node)}
      {@const grow = allowGrow && (node.grow === true || treeHasGrow(kids))}
      <VStack spacing={spacingOf(node.gap, 'default')} halign={halignOf(node.align)} padding={spacingOf(node.padding, 'none')} {grow} title={node.tooltip}>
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
          title={node.tooltip ?? lift.tooltip}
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
          title={node.tooltip}
        >
          <ViewNodes nodes={childNodes(node)} />
        </HStack>
      {/if}
    {:else if node.type === 'form'}
      <Form title={node.tooltip}>
        <ViewNodes nodes={childNodes(node)} />
      </Form>
    {:else if node.type === 'grid'}
      <Grid
        cols={typeof node.columns === 'number' ? node.columns : undefined}
        min={node.min === 'sm' || node.min === 'md' || node.min === 'lg' ? node.min : undefined}
        spacing={spacingOf(node.gap, 'default')}
        title={node.tooltip}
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
      <ScrollView grow={false} maxHeight={typeof node.height === 'number' ? `${node.height}px` : node.height} title={node.tooltip}>
        <ViewNodes nodes={childNodes(node)} />
      </ScrollView>
    {:else if node.type === 'divider'}
      <Divider />
    {:else if node.type === 'spacer'}
      <Spacer size={spacingOf(node.size, 'default')} grow={node.grow === true} />
    {:else if node.type === 'text'}
      {#if node.style === 'title'}
        <Text variant="section-title" text={node.text} title={node.tooltip} />
      {:else if node.style === 'caption'}
        <Text variant="caption" text={node.text} title={node.tooltip} />
      {:else if node.style === 'mono'}
        <Text mono text={node.text} title={node.tooltip} />
      {:else if node.tint === 'neutral'}
        <Text foregroundStyle="secondary" text={node.text} title={node.tooltip} />
      {:else}
        <Text tint={node.tint ? tintOf(node.tint) : undefined} text={node.text} title={node.tooltip} />
      {/if}
    {:else if node.type === 'markdown'}
      {#await import('$lib/markdown') then markdown}
        <div class="markdown" title={node.tooltip}>{@html markdown.renderMarkdown(node.text ?? '')}</div>
      {:catch}
        <Text text={node.text ?? ''} title={node.tooltip} />
      {/await}
    {:else if node.type === 'banner'}
      <Banner tint={node.tint ? tintOf(node.tint) : 'info'} text={node.title ? `${node.title}: ${node.text ?? ''}` : (node.text ?? '')} title={node.tooltip} />
    {:else if node.type === 'badge'}
      <Chip text={node.text ?? ''} tint={tintOf(node.tint)} icon={node.icon as IconName | undefined} title={node.tooltip} size="sm" />
    {:else if node.type === 'modalities'}
      {#if (node.input?.length ?? 0) > 0 || (node.output?.length ?? 0) > 0}
        {#if node.tooltip}
          <span title={node.tooltip}><ModalitiesFlow modalities={{ input: node.input, output: node.output }} size="sm" /></span>
        {:else}
          <ModalitiesFlow modalities={{ input: node.input, output: node.output }} size="sm" />
        {/if}
      {:else}
        <Text size="sm" foregroundStyle="tertiary" title={node.tooltip}>—</Text>
      {/if}
    {:else if node.type === 'status'}
      {@const statusTint = statusTints[typeof node.value === 'string' ? node.value : 'idle'] ?? 'neutral'}
      {#if statusTint === 'neutral'}
        <Text foregroundStyle="secondary" text={node.text} title={node.tooltip} />
      {:else}
        <Text tint={statusTint} text={node.text} title={node.tooltip} />
      {/if}
    {:else if node.type === 'icon'}
      <Icon name={node.text as IconName} tint={node.tint ? tintOf(node.tint) : undefined} title={node.tooltip} />
    {:else if node.type === 'image'}
      {@const imageSrc = safeImageUrl(node.src)}
      {#if imageSrc}
        <Image src={imageSrc} alt={node.alt} width={node.width} height={node.height} title={node.tooltip} />
      {/if}
    {:else if node.type === 'code'}
      {#snippet code()}
        <CodeBlock text={node.text ?? ''} lang={node.language} />
      {/snippet}
      {@render control(node, code)}
    {:else if node.type === 'link'}
      {@const linkUrl = safeLinkUrl(node.url, node.external !== false)}
      {#if linkUrl}
        {#if node.style === 'button'}
          <Button buttonStyle="neutral" href={linkUrl} external={node.external !== false} text={node.text ?? linkUrl} title={node.tooltip ?? ''} />
        {:else}
          <a href={linkUrl} target={node.external === false ? undefined : '_blank'} rel={node.external === false ? undefined : 'noopener noreferrer'} title={node.tooltip}>
            <Text tint="accent" text={node.text ?? linkUrl} />
          </a>
        {/if}
      {/if}
    {:else if node.type === 'progress' || node.type === 'meter'}
      {@const maximum = typeof node.max === 'number' && Number.isFinite(node.max) && node.max > 0 ? node.max : node.type === 'meter' ? 100 : 1}
      {#if typeof node.value === 'number' && Number.isFinite(node.value)}
        <VStack spacing="tight" title={node.tooltip}>
          {#if node.label || node.text}
            <HStack spacing="tight">
              <Text variant="caption" text={node.label ?? node.text} />
              <Spacer grow />
              <Text variant="caption" text={`${numberText(node.value)} / ${maximum}`} />
            </HStack>
          {/if}
          <ProgressView value={Math.min(1, Math.max(0, node.value / maximum))} tint={node.tint === 'success' || node.tint === 'warning' || node.tint === 'danger' ? node.tint : 'accent'} />
        </VStack>
      {:else if node.text}
        <!-- a line of the form it waits with, not a stand-in for missing content -->
        <HStack spacing="tight" valign="center" role="status" title={node.tooltip}>
          <Icon name="progress_activity" spin foregroundStyle="secondary" />
          <Text foregroundStyle="secondary" text={node.text} />
        </HStack>
      {:else}
        <ProgressView title={node.tooltip} />
      {/if}
    {:else if node.type === 'stat'}
      <Stat label={node.label ?? ''} value={`${numberText(node.value)}${node.unit ? ` ${node.unit}` : ''}`} hint={node.trend} title={node.tooltip} />
    {:else if node.type === 'time'}
      {#if node.style === 'date' || node.style === 'datetime'}
        <Text text={node.style === 'date' ? dateOf(node.at).toLocaleDateString() : dateOf(node.at).toLocaleString()} title={node.tooltip} />
      {:else}
        <Text title={node.tooltip}><RelativeTime date={dateOf(node.at)} /></Text>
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
          title={node.label && !bareLabels ? undefined : node.tooltip}
          onchange={(value) => host.edit(node, value)}
        />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'number'}
      {@const numberError = fieldError(node)}
      {#snippet field()}
        <VStack spacing="tight">
          <HStack spacing="tight" valign="center">
            <TextField
              type="number"
              min={typeof node.min === 'number' && Number.isFinite(node.min) ? node.min : undefined}
              max={typeof node.max === 'number' && Number.isFinite(node.max) ? node.max : undefined}
              step={typeof node.step === 'number' && Number.isFinite(node.step) && node.step > 0 ? node.step : 'any'}
              grow
              value={numberFieldValue(node)}
              disabled={disabledOf(node)}
              aria-invalid={numberError ? true : undefined}
              title={node.label && !bareLabels ? undefined : node.tooltip}
              onchange={(value) => changeNumber(node, value)}
            />
            {#if node.unit}
              <Text foregroundStyle="secondary" text={node.unit} />
            {/if}
          </HStack>
          {#if !node.label && numberError}
            <Text size="xs" tint="danger" text={numberError} />
          {/if}
        </VStack>
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'date'}
      {#snippet field()}
        <TextField type="date" value={textOf(node)} disabled={disabledOf(node)} title={node.label && !bareLabels ? undefined : node.tooltip} onchange={(value) => host.edit(node, value)} />
      {/snippet}
      {@render control(node, field)}
    {:else if node.type === 'search'}
      {#snippet field()}
        <SearchField
          bind:value={() => textOf(node), (value) => host.edit(node, value, true)}
          placeholder={node.placeholder}
          grow={node.grow === true}
          disabled={disabledOf(node)}
          title={node.label && !bareLabels ? undefined : node.tooltip}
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
          title={node.label && !bareLabels ? undefined : node.tooltip}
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
        <FilePicker accept={acceptList(node.accept)} disabled={disabledOf(node)} title={node.label && !bareLabels ? undefined : node.tooltip} onpick={(files) => void pickFile(node, files)} />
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
            title={node.label && !bareLabels ? undefined : node.tooltip}
            onpick={(files) => void host.startUpload(node, files)}
          />
          {#if host.uploadBusy && host.uploadBind === node.bind}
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
      <Toggle label={node.label ?? ''} checked={flagOf(node)} disabled={disabledOf(node)} title={node.tooltip} onchange={(value) => host.edit(node, value)} />
    {:else if node.type === 'checkbox'}
      <Checkbox label={node.label ?? ''} checked={flagOf(node)} disabled={disabledOf(node)} title={node.tooltip} onchange={(value) => host.edit(node, value)} />
    {:else if node.type === 'slider'}
      {#snippet field()}
        <Slider
          value={numberOf(node)}
          min={typeof node.min === 'number' && Number.isFinite(node.min) ? node.min : 0}
          max={typeof node.max === 'number' && Number.isFinite(node.max) ? node.max : 100}
          step={typeof node.step === 'number' && Number.isFinite(node.step) && node.step > 0 ? node.step : 1}
          disabled={disabledOf(node)}
          title={node.label && !bareLabels ? undefined : node.tooltip}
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
        loading={Boolean(node.on_click) && node.busy === true && host.busy && host.busyHandle === node.on_click}
        disabled={disabledOf(node) || (Boolean(node.on_click) && host.busy && host.busyHandle === node.on_click)}
        onclick={(event) => click(node, event)}
      />
    {:else if node.type === 'menu'}
      <ViewMenu {node} />
    {:else if node.type === 'table' || node.type === 'list'}
      <ViewTable {node} {allowGrow} />
    {/if}
  {/if}
{/each}

<style>
  .markdown :global(p) {
    margin: 0;
  }
</style>
