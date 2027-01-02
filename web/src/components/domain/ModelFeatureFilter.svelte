<script lang="ts">
  // Modality and capability filters of a model list. Only what some row has is offered; a row
  // must match every picked filter (see hasFeature).
  import { Chip, Grid, HStack, Section, Text } from '@fuckyouryan/fui'
  import { CAPABILITY_META, hasFeature } from '$lib/capabilities'
  import { modalityIcon, modalityTint } from '$lib/modalities'
  import { t, type TranslationKey } from '$lib/i18n.svelte'
  import type { ModelsTableModel } from './ModelsTable.svelte'

  let { models, picked = $bindable(), embedded = false }: {
    /** the rows before any filter, so a picked chip never hides its own siblings */
    models: ModelsTableModel[]
    /** keys "mod:<name>" and capability names */
    picked: string[]
    /** omit the outer Section wrapper when already inside a filtering block */
    embedded?: boolean
  } = $props()

  // Text is everywhere, so it is not offered.
  const MODALITY_ORDER = ['image', 'audio', 'video', 'file', 'speech', 'transcription', 'embedding']

  const modalityOptions = $derived(MODALITY_ORDER.filter((mod) => models.some((m) => hasFeature(m, 'mod:' + mod))))
  const capabilityOptions = $derived(Object.keys(CAPABILITY_META).filter((cap) => models.some((m) => hasFeature(m, cap))))

  function toggle(key: string): void {
    picked = picked.includes(key) ? picked.filter((k) => k !== key) : [...picked, key]
  }
</script>

{#snippet content()}
  <Grid cols="max-content 1fr" valign="center">
    {#if modalityOptions.length > 0}
      <Text size="sm" trim foregroundStyle="secondary">{t('models.filter.modalities')}</Text>
      <HStack spacing="tight" wrap valign="center">
        {#each modalityOptions as mod (mod)}
          <Chip
            icon={modalityIcon(mod)}
            text={t(`modality.${mod}` as TranslationKey)}
            tint={modalityTint(mod)}
            selected={picked.includes('mod:' + mod)}
            onclick={() => toggle('mod:' + mod)}
          />
        {/each}
      </HStack>
    {/if}
    {#if capabilityOptions.length > 0}
      <Text size="sm" trim foregroundStyle="secondary">{t('models.filter.capabilities')}</Text>
      <HStack spacing="tight" wrap valign="center">
        {#each capabilityOptions as cap (cap)}
          {@const meta = CAPABILITY_META[cap]}
          <Chip
            icon={meta.icon}
            text={t(meta.label)}
            title={t(meta.hint)}
            tint={meta.chipTint}
            selected={picked.includes(cap)}
            onclick={() => toggle(cap)}
          />
        {/each}
      </HStack>
    {/if}
  </Grid>
{/snippet}

{#if modalityOptions.length > 0 || capabilityOptions.length > 0}
  <!-- every chip wears its modality or capability colour, the unpicked ones muted -->
  {#if embedded}
    {@render content()}
  {:else}
    <Section title={t('models.filter.label')}>
      {@render content()}
    </Section>
  {/if}
{/if}
