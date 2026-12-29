/** Hash hosts for plugin pages. Later hosts such as MCP pages register here. */

export interface PluginPageMatch {
  host: 'settings_page' | 'plugin_page'
  providerId?: string
  pluginId?: string
  pageId: string
  params: string[]
}

export interface PluginPageHost {
  match(panel: string, segments: string[]): PluginPageMatch | null
}

function decodeSegment(segment: string): string {
  try {
    return decodeURIComponent(segment)
  } catch {
    return segment
  }
}

export function hashSegments(hash: string): string[] {
  return hash.replace(/^#\/?/, '').split('/').filter(Boolean).map(decodeSegment)
}

const settingsPageHost: PluginPageHost = {
  match(panel, segments) {
    if (panel !== 'providers' || segments[1] !== 'settings' || !segments[0] || !segments[2]) return null
    return {
      host: 'settings_page',
      providerId: segments[0],
      pageId: segments[2],
      params: segments.slice(3),
    }
  },
}

const pluginPageHost: PluginPageHost = {
  match(panel, segments) {
    if (panel !== 'plugins' || segments[1] !== 'page' || !segments[0] || !segments[2] || segments.length !== 3) return null
    return {
      host: 'plugin_page',
      pluginId: segments[0],
      pageId: segments[2],
      params: [],
    }
  },
}

/** Register another host without changing the page renderer. */
export const pluginPageHosts: PluginPageHost[] = [settingsPageHost, pluginPageHost]

export function matchPluginPage(panel: string, segments: string[]): PluginPageMatch | null {
  for (const host of pluginPageHosts) {
    const matched = host.match(panel, segments)
    if (matched) return matched
  }
  return null
}

export function encodePathParam(value: string): string {
  return encodeURIComponent(value)
}

export function settingsHubHref(providerId: string): string {
  return `#/providers/${encodePathParam(providerId)}/settings`
}

export function settingsPageHref(providerId: string, pageId: string, paramNames: string[], params: Record<string, string>): string {
  const parts = ['#/providers', encodePathParam(providerId), 'settings', encodePathParam(pageId)]
  for (const name of paramNames) {
    parts.push(encodePathParam(params[name] ?? ''))
  }
  return parts.join('/')
}

export function pluginPageHref(pluginId: string, pageId: string): string {
  return `#/plugins/${encodePathParam(pluginId)}/page/${encodePathParam(pageId)}`
}

export function pluginPageKey(match: PluginPageMatch): string {
  if (match.host === 'settings_page') {
    return `providers/${match.providerId}/settings/${match.pageId}/${match.params.map(encodePathParam).join('/')}`
  }
  return `plugins/${match.pluginId}/page/${match.pageId}`
}
