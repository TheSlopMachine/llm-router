<script lang="ts">
  import { Banner, Button, Chip, HStack, Picker, SearchField, Spacer, VStack } from '@fuckyouryan/fui'
  import {
    SINCE_PRESETS,
    TAIL_OPTIONS,
    type DockerLogLevelFilter,
    type DockerLogSincePreset,
  } from '$lib/docker-logs'
  import { n, t } from '$lib/i18n.svelte'
  import LiveToggle from '../../../components/LiveToggle.svelte'

  let {
    part = 'full',
    filterCount = 0,
    live,
    liveAvailable,
    level,
    since,
    tail,
    windowLabel = '',
    showTimestamps,
    wrapLines,
    caseSensitive,
    useRegex,
    regexError = '',
    search = $bindable(''),
    loading,
    onlive,
    onlevel,
    onsince,
    ontail,
    onclearwindow,
    ontimestamps,
    onwrap,
    oncasesensitive,
    onregex,
    onrefresh,
    onfilters,
  }: {
    /** full: wide screens; bar: mobile search bar; settings: mobile filters modal */
    part?: 'full' | 'bar' | 'settings'
    filterCount?: number
    live: boolean
    liveAvailable: boolean
    level: DockerLogLevelFilter
    since: DockerLogSincePreset
    tail: number
    /** non-empty when showing a fixed surrounding-lines window */
    windowLabel?: string
    showTimestamps: boolean
    wrapLines: boolean
    caseSensitive: boolean
    useRegex: boolean
    regexError?: string
    search?: string
    loading: boolean
    onlive: (next: boolean) => void
    onlevel: (next: DockerLogLevelFilter) => void
    onsince: (next: DockerLogSincePreset) => void
    ontail: (next: number) => void
    onclearwindow: () => void
    ontimestamps: (next: boolean) => void
    onwrap: (next: boolean) => void
    oncasesensitive: (next: boolean) => void
    onregex: (next: boolean) => void
    onrefresh: () => void
    onfilters?: () => void
  } = $props()

  const levelOptions = $derived([
    { value: 'all', label: t('providers.docker.logs.level_all.label') },
    { value: 'warn', label: t('providers.docker.logs.level_warn.label') },
    { value: 'error', label: t('providers.docker.logs.level_error.label') },
  ])

  const sinceOptions = $derived(
    SINCE_PRESETS.map((preset) => ({ value: preset.id, label: t(preset.label) })),
  )

  const tailOptions = $derived(
    TAIL_OPTIONS.map((count) => ({
      value: String(count),
      label: n(count, 'units.log_line.one', 'units.log_line.many'),
    })),
  )

  function levelLabel(value: DockerLogLevelFilter): string {
    if (value === 'warn') return t('providers.docker.logs.level_warn.label')
    if (value === 'error') return t('providers.docker.logs.level_error.label')
    return t('providers.docker.logs.level_all.label')
  }

  function sinceLabel(value: DockerLogSincePreset): string {
    const preset = SINCE_PRESETS.find((candidate) => candidate.id === value)
    return preset ? t(preset.label) : value
  }
</script>

{#snippet liveButton(iconOnly: boolean)}
  <LiveToggle live={live && liveAvailable} disabled={!liveAvailable} {iconOnly} onchange={onlive} />
{/snippet}

{#snippet searchToggles()}
  <Button
    buttonStyle="neutral"
    tint={caseSensitive ? 'accent' : undefined}
    icon={{ name: 'match_case' }}
    title={t('providers.docker.logs.match_case.label')}
    ariaLabel={t('providers.docker.logs.match_case.label')}
    aria-pressed={caseSensitive}
    onclick={() => oncasesensitive(!caseSensitive)}
  />
  <Button
    buttonStyle="neutral"
    tint={useRegex ? 'accent' : undefined}
    icon={{ name: 'regular_expression' }}
    title={t('providers.docker.logs.regex.label')}
    ariaLabel={t('providers.docker.logs.regex.label')}
    aria-pressed={useRegex}
    onclick={() => onregex(!useRegex)}
  />
{/snippet}

{#snippet viewToggles()}
  <Button
    buttonStyle="neutral"
    tint={showTimestamps ? 'accent' : undefined}
    icon={{ name: 'schedule' }}
    title={t('providers.docker.logs.timestamps.label')}
    ariaLabel={t('providers.docker.logs.timestamps.label')}
    aria-pressed={showTimestamps}
    onclick={() => ontimestamps(!showTimestamps)}
  />
  <Button
    buttonStyle="neutral"
    tint={wrapLines ? 'accent' : undefined}
    icon={{ name: 'wrap_text' }}
    title={t('providers.docker.logs.wrap.label')}
    ariaLabel={t('providers.docker.logs.wrap.label')}
    aria-pressed={wrapLines}
    onclick={() => onwrap(!wrapLines)}
  />
{/snippet}

{#snippet activeChips(includeControls: boolean)}
  {#if windowLabel || (includeControls && (level !== 'all' || since !== 'all' || caseSensitive || useRegex))}
    <HStack spacing="tight" valign="center" wrap>
      {#if windowLabel}
        <Chip
          text={`${t('providers.docker.logs.window.label')}: ${windowLabel}`}
          icon="history"
          tint="accent"
          removeLabel={t('common.actions.remove')}
          onremove={onclearwindow}
        />
      {/if}
      {#if includeControls && level !== 'all'}
        <Chip
          text={`${t('providers.docker.logs.level.label')}: ${levelLabel(level)}`}
          tint={level === 'error' ? 'danger' : 'warning'}
          removeLabel={t('common.actions.remove')}
          onremove={() => onlevel('all')}
        />
      {/if}
      {#if includeControls && !windowLabel && since !== 'all'}
        <Chip
          text={`${t('providers.docker.logs.since.label')}: ${sinceLabel(since)}`}
          tint="accent"
          removeLabel={t('common.actions.remove')}
          onremove={() => onsince('all')}
        />
      {/if}
      {#if includeControls && caseSensitive}
        <Chip
          text={t('providers.docker.logs.match_case.label')}
          tint="accent"
          removeLabel={t('common.actions.remove')}
          onremove={() => oncasesensitive(false)}
        />
      {/if}
      {#if includeControls && useRegex}
        <Chip
          text={t('providers.docker.logs.regex.label')}
          tint="accent"
          removeLabel={t('common.actions.remove')}
          onremove={() => onregex(false)}
        />
      {/if}
    </HStack>
  {/if}
{/snippet}

{#if part === 'bar'}
  <VStack>
    <HStack valign="center">
      {@render liveButton(true)}
      <SearchField bind:value={search} placeholder={t('providers.docker.logs.search.placeholder')} fill="sm" />
      <Button
        buttonStyle={filterCount > 0 ? 'prominent' : 'neutral'}
        icon={{ name: 'filter_list' }}
        text={filterCount > 0 ? `${filterCount}` : undefined}
        title={t('metrics.logs.filters.action')}
        ariaLabel={t('metrics.logs.filters.action')}
        onclick={() => onfilters?.()}
      />
    </HStack>
    {@render activeChips(true)}
    {#if regexError}
      <Banner tint="danger" text={`${t('providers.docker.logs.regex_invalid.error')}: ${regexError}`} />
    {/if}
  </VStack>
{:else if part === 'settings'}
  <VStack spacing="group">
    <HStack valign="center" wrap>
      <Picker
        value={level}
        options={levelOptions}
        ariaLabel={t('providers.docker.logs.level.label')}
        onchange={(next) => onlevel(next as DockerLogLevelFilter)}
        fill="sm"
      />
      <Picker
        value={since}
        options={sinceOptions}
        ariaLabel={t('providers.docker.logs.since.label')}
        disabled={windowLabel !== ''}
        onchange={(next) => onsince(next as DockerLogSincePreset)}
        fill="sm"
      />
      <Picker
        value={String(tail)}
        options={tailOptions}
        ariaLabel={t('providers.docker.logs.tail.label')}
        onchange={(next) => ontail(Number(next))}
        fill="sm"
      />
    </HStack>
    <HStack valign="center" wrap>
      {@render searchToggles()}
      {@render viewToggles()}
      <Spacer />
      <Button
        buttonStyle="neutral"
        icon={{ name: 'refresh' }}
        title={t('common.actions.refresh')}
        ariaLabel={t('common.actions.refresh')}
        disabled={loading}
        onclick={onrefresh}
      />
    </HStack>
  </VStack>
{:else}
  <VStack>
    <HStack valign="center" wrap>
      <Picker
        value={level}
        options={levelOptions}
        ariaLabel={t('providers.docker.logs.level.label')}
        autoWidth
        onchange={(next) => onlevel(next as DockerLogLevelFilter)}
      />
      <Picker
        value={since}
        options={sinceOptions}
        ariaLabel={t('providers.docker.logs.since.label')}
        disabled={windowLabel !== ''}
        autoWidth
        onchange={(next) => onsince(next as DockerLogSincePreset)}
      />
      <Picker
        value={String(tail)}
        options={tailOptions}
        ariaLabel={t('providers.docker.logs.tail.label')}
        autoWidth
        onchange={(next) => ontail(Number(next))}
      />
      <Spacer />
      {@render viewToggles()}
      <Button
        buttonStyle="neutral"
        icon={{ name: 'refresh' }}
        title={t('common.actions.refresh')}
        ariaLabel={t('common.actions.refresh')}
        disabled={loading}
        onclick={onrefresh}
      />
      {@render liveButton(false)}
    </HStack>

    <HStack valign="center">
      <SearchField bind:value={search} placeholder={t('providers.docker.logs.search.placeholder')} grow />
      {@render searchToggles()}
    </HStack>

    {@render activeChips(false)}

    {#if regexError}
      <Banner tint="danger" text={`${t('providers.docker.logs.regex_invalid.error')}: ${regexError}`} />
    {/if}
  </VStack>
{/if}
