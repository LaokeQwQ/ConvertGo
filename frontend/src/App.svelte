<script lang="ts">
  import { onMount } from 'svelte'
  import { fade, fly } from 'svelte/transition'
  import { EventsOn } from '../wailsjs/runtime/runtime.js'
  import Queue from './routes/Queue.svelte'
  import SettingsScreen from './routes/Settings.svelte'
  import { api, errorText } from './lib/api'
  import { applyAppearance, defaults, setWindowTitle } from './lib/appearance'
  import { translator } from './lib/i18n'
  import { compareVersions } from './lib/versions'
  import type { JobsSummary, Release, Settings, SleepInhibitionStatus, ToastItem, ToastKind } from './lib/types'

  let screen: 'queue' | 'settings' = 'queue'
  let settings: Settings | null = null
  let preview: Settings | null = null
  let loading = true
  let loadError = ''
  let fonts: string[] = []
  let fontError = ''
  let currentVersion = ''
  let versionError = ''
  let systemDark = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(prefers-color-scheme: dark)').matches
    : false
  let reducedMotion = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
    ? window.matchMedia('(prefers-reduced-motion: reduce)').matches
    : false
  let active = false
  let automaticRelease: Release | null = null
  let automaticUpdateError = ''
  let automaticTimer: ReturnType<typeof setInterval> | undefined
  let sleepStatus: SleepInhibitionStatus = { active: false, error: '' }
  let receivedSleepEvent = false
  let updateGeneration = 0
  let settingsGeneration = 0
  let hadLoadError = false
  let configurationRevision = 0
  let jobsSummary: JobsSummary = { active: 0, queued: 0, progressPercent: null }
  let toasts: ToastItem[] = []
  let nextToastId = 0
  let dragDepth = 0
  let draggingOver = false
  let scrolled = false
  const toastTimers = new Map<number, ReturnType<typeof setTimeout>>()

  const initial = defaults(typeof navigator === 'undefined' ? [] : navigator.languages)

  $: appearance = preview || settings || initial
  $: t = translator(appearance.locale)
  $: applyAppearance(appearance, fonts, systemDark)
  $: hasNewerUpdate = !!automaticRelease && (
    currentVersion === 'dev' ||
    (!!currentVersion && compareVersions(automaticRelease.version, currentVersion) === 1)
  )
  $: navJobCount = jobsSummary.active + jobsSummary.queued
  $: {
    if (jobsSummary.active > 0) {
      const label = jobsSummary.progressPercent !== null
        ? `ConvertGo — ${jobsSummary.progressPercent}% (${jobsSummary.active})`
        : `ConvertGo — ${t('running')} (${jobsSummary.active})`
      setWindowTitle(label)
    } else {
      setWindowTitle('ConvertGo')
    }
  }

  onMount(() => {
    active = true
    const onScroll = () => {
      scrolled = window.scrollY > 4
    }
    onScroll()
    window.addEventListener('scroll', onScroll, { passive: true })

    const media = window.matchMedia('(prefers-color-scheme: dark)')
    systemDark = media.matches
    const changed = (event: MediaQueryListEvent) => { systemDark = event.matches }
    media.addEventListener('change', changed)

    const motion = window.matchMedia('(prefers-reduced-motion: reduce)')
    reducedMotion = motion.matches
    const motionChanged = (event: MediaQueryListEvent) => { reducedMotion = event.matches }
    motion.addEventListener('change', motionChanged)

    const stopSleep = EventsOn('sleep:status', (status: SleepInhibitionStatus) => {
      receivedSleepEvent = true
      sleepStatus = status
    })
    void api.getSleepInhibitionStatus().then(status => {
      if (active && !receivedSleepEvent) sleepStatus = status
    }).catch(() => {})

    const rt = (window as unknown as {
      runtime?: {
        OnFileDrop?: (cb: (x: number, y: number, paths: string[]) => void, useDropTarget: boolean) => void
        OnFileDropOff?: () => void
      }
    }).runtime
    const registeredNativeDrop = typeof rt?.OnFileDrop === 'function'
    if (registeredNativeDrop) {
      rt!.OnFileDrop!(() => {}, true)
    }

    const hasFileTransfer = (event: DragEvent) => Array.from(event.dataTransfer?.types ?? []).includes('Files')
    const onDragEnter = (event: DragEvent) => {
      if (!hasFileTransfer(event)) return
      event.preventDefault()
      dragDepth++
      draggingOver = true
    }
    const onDragOver = (event: DragEvent) => {
      if (!hasFileTransfer(event)) return
      event.preventDefault()
    }
    const onDragLeave = (event: DragEvent) => {
      if (!hasFileTransfer(event)) return
      event.preventDefault()
      dragDepth = Math.max(0, dragDepth - 1)
      if (dragDepth === 0) draggingOver = false
    }
    const onDrop = (event: DragEvent) => {
      if (!hasFileTransfer(event)) return
      event.preventDefault()
      dragDepth = 0
      draggingOver = false
    }
    window.addEventListener('dragenter', onDragEnter)
    window.addEventListener('dragover', onDragOver)
    window.addEventListener('dragleave', onDragLeave)
    window.addEventListener('drop', onDrop)

    void loadSettings()
    void loadFonts()
    void api.getCurrentVersion()
      .then(value => { if (active) currentVersion = value })
      .catch(cause => { if (active) versionError = errorText(cause) })

    return () => {
      active = false
      window.removeEventListener('scroll', onScroll)
      media.removeEventListener('change', changed)
      motion.removeEventListener('change', motionChanged)
      window.removeEventListener('dragenter', onDragEnter)
      window.removeEventListener('dragover', onDragOver)
      window.removeEventListener('dragleave', onDragLeave)
      window.removeEventListener('drop', onDrop)
      if (registeredNativeDrop && typeof rt?.OnFileDropOff === 'function') {
        rt.OnFileDropOff()
      }
      stopSleep()
      clearInterval(automaticTimer)
      for (const timer of toastTimers.values()) clearTimeout(timer)
      toastTimers.clear()
      updateGeneration++
      settingsGeneration++
    }
  })

  function pushToast(kind: ToastKind, message: string) {
    if (!active || !message) return
    const id = ++nextToastId
    toasts = [...toasts.slice(-3), { id, kind, message }]
    const timer = setTimeout(() => { dismissToast(id) }, 4200)
    toastTimers.set(id, timer)
  }

  function dismissToast(id: number) {
    const timer = toastTimers.get(id)
    if (timer) {
      clearTimeout(timer)
      toastTimers.delete(id)
    }
    toasts = toasts.filter(item => item.id !== id)
  }

  async function loadSettings() {
    const gen = ++settingsGeneration
    loading = true
    loadError = ''
    try {
      const loaded = await api.getSettings()
      if (!active || gen !== settingsGeneration) return
      settings = loaded
      configureAutomaticChecks(loaded)
      if (hadLoadError) {
        hadLoadError = false
        configurationRevision++
      }
    } catch (cause) {
      if (active && gen === settingsGeneration) {
        loadError = errorText(cause)
        settings = null
        hadLoadError = true
      }
    } finally {
      if (active && gen === settingsGeneration) loading = false
    }
  }

  async function loadFonts() {
    fontError = ''
    try {
      const loaded = await api.listFonts()
      if (active) fonts = loaded
    } catch (cause) {
      if (active) {
        fonts = []
        fontError = errorText(cause)
      }
    }
  }

  function configureAutomaticChecks(saved: Settings) {
    clearInterval(automaticTimer)
    const generation = ++updateGeneration
    automaticRelease = null
    automaticUpdateError = ''
    if (!saved.auto_check_updates) return
    const check = async () => {
      try {
        const release = await api.checkForUpdate()
        if (generation === updateGeneration) {
          automaticRelease = release
          automaticUpdateError = ''
        }
      } catch (cause) {
        if (generation === updateGeneration) automaticUpdateError = errorText(cause)
      }
    }
    void check()
    automaticTimer = setInterval(() => { void check() }, 6 * 60 * 60 * 1000)
  }

  function previewSettings(value: Settings | null) {
    preview = value
  }

  function settingsSaved(saved: Settings) {
    const previous = settings
    const engineChanged = previous?.ffmpeg_path !== saved.ffmpeg_path
    const updateChanged = !previous ||
      previous.auto_check_updates !== saved.auto_check_updates ||
      previous.update_source !== saved.update_source ||
      (previous.update_source === 'mirror' ? previous.update_mirror_url : '') !==
        (saved.update_source === 'mirror' ? saved.update_mirror_url : '')
    settings = saved
    preview = null
    if (updateChanged) configureAutomaticChecks(saved)
    if (engineChanged) configurationRevision++
  }

  function switchScreen(target: 'queue' | 'settings') {
    if (screen === target) return
    screen = target
    if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
      window.scrollTo({ top: 0 })
    }
    scrolled = false
  }

  function handleFilesDropped(count: number) {
    dragDepth = 0
    draggingOver = false
    if (screen !== 'queue') {
      switchScreen('queue')
    }
    pushToast('info', t('filesAddedToast', { count }))
  }
</script>

<div class="application-shell" class:dragging-over={draggingOver}>
  <div class="drop-overlay" aria-hidden="true">
    <div class="drop-overlay-card">
      <p>{t('dropHint')}</p>
    </div>
  </div>

  <header class="app-bar" class:app-bar-scrolled={scrolled}>
    <div class="app-bar-inner">
      <div class="wordmark">ConvertGo<span>{t('localOnly')}</span></div>
      <nav aria-label="ConvertGo">
        <button
          class:current={screen === 'queue'}
          aria-current={screen === 'queue' ? 'page' : undefined}
          on:click={() => switchScreen('queue')}
        >
          {t('queue')}
          {#if navJobCount > 0}
            <span class="nav-badge" class:nav-badge-active={jobsSummary.active > 0} aria-hidden="true">{navJobCount}</span>
          {/if}
        </button>
        <button
          class:current={screen === 'settings'}
          aria-current={screen === 'settings' ? 'page' : undefined}
          title={hasNewerUpdate && automaticRelease ? t('updateAvailable', { version: automaticRelease.version }) : undefined}
          on:click={() => switchScreen('settings')}
        >
          {t('settings')}
          {#if hasNewerUpdate}
            <span class="nav-dot" aria-hidden="true"></span>
          {/if}
        </button>
      </nav>
    </div>
  </header>

  <main>
    {#if loadError && screen === 'queue'}
      <div role="alert" class="settings-warning">
        <span>{t('settingsLoadError')}</span>
        <button on:click={() => switchScreen('settings')}>{t('settings')}</button>
      </div>
    {/if}
    <div hidden={screen !== 'queue'}>
      <Queue
        locale={appearance.locale}
        {configurationRevision}
        blocked={loading || !settings || !!loadError}
        isVisible={screen === 'queue'}
        sleepStatusError={sleepStatus.error}
        onJobsSummary={summary => { jobsSummary = summary }}
        onToast={pushToast}
        onFilesDropped={handleFilesDropped}
      />
    </div>
    {#if screen === 'settings'}
      <SettingsScreen
        locale={appearance.locale}
        {settings}
        {loading}
        {loadError}
        {fonts}
        {fontError}
        {automaticRelease}
        {automaticUpdateError}
        {currentVersion}
        {versionError}
        {systemDark}
        sleepStatusActive={sleepStatus.active}
        sleepStatusError={sleepStatus.error}
        onRetry={loadSettings}
        onSaved={settingsSaved}
        onPreview={previewSettings}
        onToast={pushToast}
      />
    {/if}
  </main>

  {#if toasts.length > 0}
    <div class="toast-stack" aria-live="polite" aria-atomic="false">
      {#each toasts as toast (toast.id)}
        <div
          class={`toast toast-${toast.kind}`}
          role="status"
          in:fly={{ y: reducedMotion ? 0 : -8, duration: reducedMotion ? 0 : 160 }}
          out:fade={{ duration: reducedMotion ? 0 : 120 }}
        >
          <span>{toast.message}</span>
          <button type="button" class="toast-dismiss" aria-label={t('dismiss')} on:click={() => dismissToast(toast.id)}>×</button>
        </div>
      {/each}
    </div>
  {/if}
</div>
