// Pure logic behind the Docker container logs page: ANSI stripping, best-effort
// level detection, search compilation, incremental merge, and formatting.
import type { Tint } from '@fuckyouryan/fui'
import type { TranslationKey } from './i18n/types'
import type { DockerLogEntry } from './types'

export type DockerLogLevel = 'debug' | 'info' | 'warn' | 'error'
export type DockerLogLevelFilter = 'all' | 'warn' | 'error'
export type DockerLogSincePreset = 'all' | '15m' | '1h' | '6h' | '24h'

export interface DockerLogLine {
  id: number
  timestamp: string
  /** ANSI-stripped text used for display, search, copy, and download */
  text: string
  level: DockerLogLevel | null
}

export const TAIL_OPTIONS: ReadonlyArray<number> = [200, 500, 1000, 2000, 5000]
export const DEFAULT_LOG_TAIL = 500
export const MAX_LOG_BUFFER = 10000

export const SINCE_PRESETS: ReadonlyArray<{ id: DockerLogSincePreset; durationMs: number; label: TranslationKey }> = [
  { id: 'all', durationMs: 0, label: 'providers.docker.logs.since_all.label' },
  { id: '15m', durationMs: 15 * 60_000, label: 'providers.docker.logs.since_15m.label' },
  { id: '1h', durationMs: 60 * 60_000, label: 'providers.docker.logs.since_1h.label' },
  { id: '6h', durationMs: 6 * 60 * 60_000, label: 'providers.docker.logs.since_6h.label' },
  { id: '24h', durationMs: 24 * 60 * 60_000, label: 'providers.docker.logs.since_24h.label' },
]

// Matches OSC (BEL or ST terminated), CSI, and two-byte ESC sequences.
const ANSI_ESCAPE = /(?:\u001b\][^\u0007\u001b]*(?:\u0007|\u001b\\)|\u001b\[[0-?]*[ -/]*[@-~]|\u001b[@-Z\\-_])/g

export function stripAnsi(text: string): string {
  return text.replace(ANSI_ESCAPE, '')
}

function normalizeLevel(token: string): DockerLogLevel {
  switch (token.toLowerCase()) {
    case 'trace':
    case 'debug':
      return 'debug'
    case 'info':
      return 'info'
    case 'warn':
    case 'warning':
      return 'warn'
    default:
      return 'error'
  }
}

const JSON_LEVEL = /"(?:level|lvl|severity)"\s*:\s*"(trace|debug|info|warn|warning|err|error|fatal|panic|crit|critical)"/i
const KV_LEVEL = /(?:^|[\s,])(?:level|lvl)=("?)(trace|debug|info|warn|warning|err|error|fatal|panic|crit|critical)\1(?=$|[\s,])/i
const BRACKET_LEVEL = /^\s*(?:\S+\s+){0,3}\[(trace|debug|info|warn|warning|err|error|fatal|panic|crit|critical)\]/i
const CHROMIUM_LEVEL = /:(ERROR|WARNING|INFO|DEBUG|FATAL):/
const LEADING_LEVEL = /^\s*\[?(?:[\d/:.TZ+-]+[\s|]+){0,3}(trace|debug|info|warn|warning|err|error|fatal|panic|crit|critical)(?=\s|:|\]|$)/i

// Best-effort level classification from explicit tokens only; plain lines return null.
export function detectLogLevel(plainText: string): DockerLogLevel | null {
  const trimmed = plainText.trimStart()
  if (trimmed.startsWith('{')) {
    const jsonMatch = JSON_LEVEL.exec(trimmed)
    if (jsonMatch) return normalizeLevel(jsonMatch[1])
  }
  const kvMatch = KV_LEVEL.exec(plainText)
  if (kvMatch) return normalizeLevel(kvMatch[2])
  const bracketMatch = BRACKET_LEVEL.exec(plainText)
  if (bracketMatch) return normalizeLevel(bracketMatch[1])
  const chromiumMatch = CHROMIUM_LEVEL.exec(plainText)
  if (chromiumMatch) return normalizeLevel(chromiumMatch[1])
  const leadingMatch = LEADING_LEVEL.exec(plainText)
  if (leadingMatch) return normalizeLevel(leadingMatch[1])
  return null
}

export function logLevelTint(level: DockerLogLevel): Tint {
  switch (level) {
    case 'debug':
      return 'neutral'
    case 'info':
      return 'info'
    case 'warn':
      return 'warning'
    case 'error':
      return 'danger'
  }
}

export function logLevelLabel(level: DockerLogLevel): TranslationKey {
  switch (level) {
    case 'debug':
      return 'metrics.logs.severity_debug.label'
    case 'info':
      return 'metrics.logs.severity_info.label'
    case 'warn':
      return 'metrics.logs.severity_warn.label'
    case 'error':
      return 'metrics.logs.severity_error.label'
  }
}

export function matchesLevelFilter(level: DockerLogLevel | null, filter: DockerLogLevelFilter): boolean {
  if (filter === 'all') return true
  if (filter === 'error') return level === 'error'
  return level === 'warn' || level === 'error'
}

export interface CompiledSearch {
  matches: (text: string) => boolean
  error: string
}

export function compileLogSearch(
  query: string,
  options: { caseSensitive: boolean; regex: boolean },
): CompiledSearch {
  if (query === '') return { matches: () => true, error: '' }
  if (options.regex) {
    try {
      const pattern = new RegExp(query, options.caseSensitive ? '' : 'i')
      return { matches: (text) => pattern.test(text), error: '' }
    } catch (err) {
      return { matches: () => false, error: err instanceof Error ? err.message : String(err) }
    }
  }
  if (options.caseSensitive) {
    return { matches: (text) => text.includes(query), error: '' }
  }
  const lowered = query.toLowerCase()
  return { matches: (text) => text.toLowerCase().includes(lowered), error: '' }
}

export function sinceIsoForPreset(preset: DockerLogSincePreset, nowMs = Date.now()): string | undefined {
  const entry = SINCE_PRESETS.find((candidate) => candidate.id === preset)
  if (!entry || entry.durationMs <= 0) return undefined
  return new Date(nowMs - entry.durationMs).toISOString()
}

export function toDockerLogLines(
  entries: ReadonlyArray<DockerLogEntry>,
  startId: number,
): { lines: DockerLogLine[]; nextId: number } {
  let id = startId
  const lines = entries.map((entry) => {
    const text = stripAnsi(entry.text)
    return {
      id: id++,
      timestamp: entry.timestamp ?? '',
      text,
      level: detectLogLevel(text),
    }
  })
  return { lines, nextId: id }
}

// Appends lines from an incremental `since=lastTimestamp` poll while deduplicating
// lines that share `lastTimestamp` by multiset count so repeated identical lines
// inside the same nanosecond are neither duplicated nor dropped.
export function mergeDockerLogLines(
  existing: ReadonlyArray<DockerLogLine>,
  incoming: ReadonlyArray<DockerLogEntry>,
  startId: number,
  cap = MAX_LOG_BUFFER,
): { lines: DockerLogLine[]; nextId: number; added: number } {
  if (incoming.length === 0) return { lines: [...existing], nextId: startId, added: 0 }
  let lastTimestamp = ''
  for (let i = existing.length - 1; i >= 0; i--) {
    if (existing[i].timestamp) {
      lastTimestamp = existing[i].timestamp
      break
    }
  }
  const boundaryCounts = new Map<string, number>()
  if (lastTimestamp) {
    for (let i = existing.length - 1; i >= 0; i--) {
      const line = existing[i]
      if (!line.timestamp) continue
      if (line.timestamp !== lastTimestamp) break
      boundaryCounts.set(line.text, (boundaryCounts.get(line.text) ?? 0) + 1)
    }
  }
  const accepted: DockerLogLine[] = []
  let id = startId
  for (const entry of incoming) {
    const timestamp = entry.timestamp ?? ''
    if (lastTimestamp && timestamp && timestamp < lastTimestamp) continue
    const text = stripAnsi(entry.text)
    if (lastTimestamp && timestamp === lastTimestamp) {
      const seen = boundaryCounts.get(text) ?? 0
      if (seen > 0) {
        boundaryCounts.set(text, seen - 1)
        continue
      }
    }
    accepted.push({
      id: id++,
      timestamp,
      text,
      level: detectLogLevel(text),
    })
  }
  if (accepted.length === 0) return { lines: [...existing], nextId: startId, added: 0 }
  const combined = [...existing, ...accepted]
  return {
    lines: combined.length > cap ? combined.slice(combined.length - cap) : combined,
    nextId: id,
    added: accepted.length,
  }
}

export function tryPrettyJson(text: string): string | null {
  const trimmed = text.trim()
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) return null
  try {
    return JSON.stringify(JSON.parse(trimmed), null, 2)
  } catch {
    return null
  }
}

export function formatDockerLogLine(line: DockerLogLine, includeTimestamp: boolean): string {
  return includeTimestamp && line.timestamp ? `${line.timestamp} ${line.text}` : line.text
}

export function formatDockerLogsText(lines: ReadonlyArray<DockerLogLine>, includeTimestamp: boolean): string {
  return lines.map((line) => formatDockerLogLine(line, includeTimestamp)).join('\n')
}

export function dockerLogsHref(providerId: string, target: string): string {
  return `#/providers/${encodeURIComponent(providerId)}/docker/logs/${encodeURIComponent(target)}`
}

export function logFileName(target: string): string {
  const safe = target.replace(/[^a-zA-Z0-9._-]+/g, '-').replace(/^-+|-+$/g, '')
  return `${safe || 'container'}.log`
}
