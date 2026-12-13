<script lang="ts">
  import { Card, CodeBlock, Grid, Stat, VStack, Text, Banner } from '@fuckyouryan/fui'
  import { t, tx } from '$lib/i18n.svelte'

  let {
    token,
    tokenName,
    scopeLabel,
    mode = 'create',
    error = ''
  }: {
    token: string | null
    tokenName: string
    scopeLabel: { providers: string; models: string; credentials: string }
    mode?: 'create' | 'regenerate'
    error?: string
  } = $props()

  let title = $derived(
    mode === 'regenerate'
      ? tx('tokens.success.regenerated_named', { name: tokenName })
      : tx('tokens.success.created_named', { name: tokenName })
  )
</script>

<VStack spacing="group">
  <VStack spacing="tight" halign="center">
    <Text variant="section-title" align="center">{title}</Text>
    <Text tag="h3" size="sm" foregroundStyle="secondary" align="center">{t('tokens.success.copy_now')}</Text>
  </VStack>

  {#if error}
    <Banner tint="danger" text={error} />
  {/if}

  <CodeBlock text={token ?? ''} />

  <Grid min="sm" spacing="group">
    {#each [
      { label: t('providers.list.title'), value: scopeLabel.providers },
      { label: t('models.list.title'), value: scopeLabel.models },
      { label: t('credentials.title_plural'), value: scopeLabel.credentials },
    ] as scope (scope.label)}
      <Card>
        <Stat label={scope.label} value={scope.value} />
      </Card>
    {/each}
  </Grid>
</VStack>
