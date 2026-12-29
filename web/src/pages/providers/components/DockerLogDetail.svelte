<script lang="ts">
  // Body of the Docker log line detail modal. Rendered inside the shared Modal shell.
  import { Button, Card, Chip, CopyButton, HStack, ScrollView, Spacer, Text, VStack } from '@fuckyouryan/fui'
  import {
    formatDockerLogLine,
    logLevelLabel,
    logLevelTint,
    tryPrettyJson,
    type DockerLogLine,
  } from '$lib/docker-logs'
  import { locale, t } from '$lib/i18n.svelte'

  let { line, timeZone, onaround, closeModal }: {
    line: DockerLogLine
    timeZone: string | undefined
    onaround: (line: DockerLogLine) => void
    closeModal: () => void
  } = $props()

  const prettyJson = $derived(tryPrettyJson(line.text))
  const copyValue = $derived(formatDockerLogLine(line, true))
  const moment = $derived(
    line.timestamp
      ? new Intl.DateTimeFormat(locale(), {
          timeZone,
          dateStyle: 'medium',
          timeStyle: 'medium',
        }).format(new Date(line.timestamp))
      : '',
  )

  function showAround(): void {
    onaround(line)
    closeModal()
  }
</script>

<VStack spacing="group">
  <HStack valign="center" wrap>
    {#if line.level !== null}
      <Chip
        size="sm"
        tint={logLevelTint(line.level)}
        text={t(logLevelLabel(line.level))}
      />
    {/if}
    {#if moment}
      <Text size="sm" mono foregroundStyle="secondary">{moment}</Text>
    {/if}
    <Spacer />
    <CopyButton text={copyValue} />
  </HStack>

  <Card>
    <ScrollView axis="y" grow={false} maxHeight="55vh">
      <Text size="sm" mono whiteSpace="pre-wrap" text={prettyJson ?? line.text} />
    </ScrollView>
  </Card>

  {#if line.timestamp}
    <Button
      buttonStyle="neutral"
      icon={{ name: 'history' }}
      text={t('providers.docker.logs.detail_around.action')}
      onclick={showAround}
    />
  {/if}
</VStack>
