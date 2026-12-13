<script lang="ts">
  import { onMount } from 'svelte'
  import { api } from './lib/api'
  import { onSessionExpired } from './lib/api-client'
  import { getErrorMessage } from './lib/errors'
  import { onUpdateStarted, routerDown } from './lib/update'
  import type { UpdateStarted } from './lib/types'
  import Login from './pages/Login.svelte'
  import Update from './pages/Update.svelte'
  import Dashboard from './pages/Dashboard.svelte'
  import { Modal, Toasts, Banner, Text, VStack } from '@fuckyouryan/fui'

  type AppState = 'loading' | 'login' | 'update' | 'dashboard'

  let appState: AppState = $state('loading')
  let error: string | null = $state(null)
  /** The update the update page waits for. */
  let update = $state<UpdateStarted | null>(null)

  onMount(async (): Promise<void> => {
    const started = startedFromAddress()
    try {
      const status = await api.status()
      if (!status.authenticated) {
        showLogin()
      } else if (started) {
        showUpdate(started)
      } else {
        showDashboard(window.location.hash || '#/metrics')
      }
    } catch (e) {
      // A reload of the update page while the router is down keeps waiting for the update.
      if (started && routerDown(e)) showUpdate(started)
      else error = getErrorMessage(e)
    }
  })

  function startedFromAddress(): UpdateStarted | null {
    if (window.location.pathname !== '/update') return null
    const query = new URLSearchParams(window.location.search)
    const requested = query.get('requested')
    const deadline = query.get('deadline')
    return requested && deadline ? { requested, deadline } : null
  }

  // The login form, the update page and the initial dashboard switch in place through the
  // history API; returning from an update reloads the document to pick up the new bundle.
  function showLogin(): void {
    if (window.location.pathname !== '/login' || window.location.hash) {
      window.history.replaceState(null, '', '/login')
    }
    appState = 'login'
  }

  function showDashboard(hash: string): void {
    if (window.location.pathname !== '/' || window.location.hash !== hash) {
      window.history.replaceState(null, '', '/' + hash)
    }
    appState = 'dashboard'
  }

  // Reload from the server after an update so the browser drops the pre-update bundle.
  function reloadDashboard(hash: string): void {
    if (window.location.pathname === '/') {
      window.location.hash = hash
      window.location.reload()
      return
    }
    window.location.replace('/' + hash)
  }

  // A reload of the update page keeps waiting for the same update.
  function showUpdate(started: UpdateStarted): void {
    window.history.replaceState(null, '', '/update?' + new URLSearchParams({ requested: started.requested, deadline: started.deadline }))
    update = started
    appState = 'update'
  }

  // A session that expires while the dashboard is open brings back the login form.
  onSessionExpired(showLogin)
  onUpdateStarted(showUpdate)

  function onLogin(): void {
    showDashboard('#/metrics')
  }

  function onLogout(): void {
    showLogin()
  }
</script>

{#if appState === 'loading'}
  <div class="splash">
    <VStack spacing="group" width="full" maxWidth="var(--app-splash-max-w)">
      <Text size="xl" weight="bold" foregroundStyle="secondary" align="center">llm-router</Text>
      {#if error}
        <Banner tint="danger" text={error} />
      {/if}
    </VStack>
  </div>
{:else if appState === 'login'}
  <Login ondone={onLogin} />
{:else if appState === 'update' && update}
  <Update started={update} ondone={() => reloadDashboard('#/settings')} />
{:else}
  <Dashboard onlogout={onLogout} />
{/if}

<Modal />
<Toasts />

<style>
  .splash {
    display: flex;
    align-items: center;
    justify-content: center;
    height: 100vh;
    height: 100dvh;
  }
</style>
