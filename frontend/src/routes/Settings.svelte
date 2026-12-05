<script lang="ts">
  import { onDestroy, onMount, tick } from 'svelte'
  import { api, errorText } from '../lib/api'
  import { resolvedTheme, settingsError, themeTokens, validAccent } from '../lib/appearance'
  import { translator } from '../lib/i18n'
  import { compareVersions } from '../lib/versions'
  import type { Locale, Release, Settings, ToastKind } from '../lib/types'

  export let locale: Locale
  export let settings: Settings | null
  export let loading = false
  export let loadError = ''
  export let fonts: string[] = []
  export let fontError = ''
  export let currentVersion = ''
  export let versionError = ''
  export let automaticRelease: Release | null = null
  export let automaticUpdateError = ''
  export let sleepStatusActive = false
  export let sleepStatusError = ''
  export let systemDark = false
  export let onRetry: () => void
  export let onSaved: (settings: Settings) => void
  export let onPreview: (settings: Settings | null) => void
  export let onToast: ((kind: ToastKind, message: string) => void) | undefined = undefined
  export let onDirtyChange: ((dirty: boolean) => void) | undefined = undefined

  let draft: Settings | null = null
  let syncedSettings: Settings | null = null
  let lastPreviewKey = ''
  let maxConcurrency: number | null = null
  let saving = false
  let checking = false
  let downloading = false
  let browsing = false
  let error = ''
  let notice = ''
  let release: Release | null = null
  let confirmDownload = false
  let confirmationEl: HTMLDivElement | null = null
  let checkGeneration = 0
  let mounted = true

  function settingsEqual(a: Settings, b: Settings): boolean {
    const mirrorA = a.update_source === 'mirror' ? a.update_mirror_url.trim() : ''
    const mirrorB = b.update_source === 'mirror' ? b.update_mirror_url.trim() : ''
    return (
      a.locale === b.locale &&
      a.theme === b.theme &&
      a.accent_hex.trim() === b.accent_hex.trim() &&
      a.font_family === b.font_family &&
      a.ffmpeg_path.trim() === b.ffmpeg_path.trim() &&
      a.max_concurrent_jobs === b.max_concurrent_jobs &&
      a.prevent_sleep === b.prevent_sleep &&
      a.update_source === b.update_source &&
      mirrorA === mirrorB &&
      a.auto_check_updates === b.auto_check_updates
    )
  }

  $: t = translator(locale)
  $: if (settings !== syncedSettings) {
    syncedSettings = settings
    draft = settings ? { ...settings } : null
    lastPreviewKey = ''
  }
  $: if (draft) {
    const previewKey = `${draft.locale}|${draft.theme}|${draft.accent_hex.trim()}|${draft.font_family}`
    if (previewKey !== lastPreviewKey) {
      lastPreviewKey = previewKey
      onPreview({ ...draft })
    }
  }
  $: normalizedDraftMirror = draft?.update_source === 'mirror' ? draft.update_mirror_url.trim() : ''
  $: normalizedSavedMirror = settings?.update_source === 'mirror' ? settings.update_mirror_url.trim() : ''
  $: sourceDirty = !!draft && !!settings && (
    draft.update_source !== settings.update_source ||
    normalizedDraftMirror !== normalizedSavedMirror
  )
  $: dirty = !!draft && !!settings && !settingsEqual(draft, settings)
  $: onDirtyChange?.(dirty)
  $: activeTheme = draft ? resolvedTheme(draft.theme, systemDark) : resolvedTheme('system', systemDark)
  $: trimmedAccent = draft ? draft.accent_hex.trim() : ''
  $: accentPickerValue = /^#[\da-f]{6}$/i.test(trimmedAccent) ? trimmedAccent : themeTokens[activeTheme].accent
  $: previewAccentColor = trimmedAccent && validAccent(trimmedAccent, activeTheme) ? trimmedAccent : themeTokens[activeTheme].accent
  $: availableRelease = release || automaticRelease
  $: versionComparison = availableRelease ? compareVersions(availableRelease.version, currentVersion) : null
  $: canDownload = !!availableRelease && (currentVersion === 'dev' || versionComparison === 1)
  $: sleepStatusLabel = sleepStatusError
    ? `${t('sleepUnavailable')} ${sleepStatusError}`
    : sleepStatusActive
      ? t('sleepActive')
      : settings?.prevent_sleep
        ? t('sleepWaiting')
        : t('sleepInactive')

  onMount(() => {
    mounted = true
    if (typeof api.getMaxConcurrency === 'function') {
      void api.getMaxConcurrency().then(limit => {
        if (mounted && Number.isInteger(limit) && limit > 0) maxConcurrency = limit
      }).catch(() => {})
    }
    return () => { mounted = false }
  })

  onDestroy(() => {
    mounted = false
    onDirtyChange?.(false)
    onPreview(null)
  })

  function preventWheelNumber(event: WheelEvent) {
    if (document.activeElement === event.currentTarget) {
      event.preventDefault()
    }
  }

  function discard() {
    if (!settings || saving || downloading) return
    draft = { ...settings }
    lastPreviewKey = ''
    error = ''
    notice = ''
  }

  async function save() {
    if (!draft || saving || downloading) return
    error = ''
    notice = ''
    const snapshot: Settings = {
      ...draft,
      accent_hex: draft.accent_hex.trim(),
      ffmpeg_path: draft.ffmpeg_path.trim(),
      update_mirror_url: draft.update_source === 'github' ? '' : draft.update_mirror_url.trim(),
      max_concurrent_jobs: Number(draft.max_concurrent_jobs),
    }
    const invalid = settingsError(snapshot, systemDark, maxConcurrency)
    if (invalid) {
      error = t(invalid)
      return
    }
    const wasSourceDirty = sourceDirty
    saving = true
    try {
      await api.saveSettings(snapshot)
      onSaved(snapshot)
      onToast?.('success', t('settingsSaved'))
      if (!mounted) return
      if (wasSourceDirty) {
        checkGeneration++
        release = null
        confirmDownload = false
      }
      draft = { ...snapshot }
      syncedSettings = snapshot
      notice = t('settingsSaved')
    } catch (cause) {
      const message = errorText(cause)
      if (!mounted) onToast?.('error', message)
      else error = message
    } finally {
      if (mounted) saving = false
    }
  }

  async function browseFFmpeg() {
    if (browsing || saving || downloading) return
    browsing = true
    error = ''
    try {
      const path = await api.selectFFmpegPath()
      if (mounted && path && draft) draft.ffmpeg_path = path
    } catch (cause) {
      if (mounted) error = errorText(cause)
    } finally {
      if (mounted) browsing = false
    }
  }

  async function checkUpdate() {
    if (checking || sourceDirty || saving || downloading) return
    const gen = ++checkGeneration
    checking = true
    error = ''
    notice = ''
    release = null
    confirmDownload = false
    try {
      const result = await api.checkForUpdate()
      if (mounted && gen === checkGeneration) release = result
    } catch (cause) {
      if (mounted && gen === checkGeneration) error = errorText(cause)
    } finally {
      if (mounted && gen === checkGeneration) checking = false
    }
  }

  async function promptDownloadConfirm() {
    confirmDownload = true
    await tick()
    confirmationEl?.scrollIntoView?.({ behavior: 'smooth', block: 'nearest' })
    confirmationEl?.focus?.()
  }

  async function downloadUpdate() {
    if (!availableRelease || !canDownload || sourceDirty || downloading) return
    const targetVersion = availableRelease.version
    downloading = true
    error = ''
    confirmDownload = false
    try {
      const downloadedPath = await api.downloadUpdate(targetVersion)
      const message = t('updateDownloaded', { path: downloadedPath })
      onToast?.('success', message)
      if (mounted) notice = message
    } catch (cause) {
      const message = errorText(cause)
      onToast?.('error', message)
      if (mounted) error = message
    } finally {
      if (mounted) downloading = false
    }
  }
</script>

<section class="screen settings-screen" aria-labelledby="settings-title">
  <header class="screen-heading">
    <div>
      <h1 id="settings-title">{t('settingsTitle')}</h1>
      <p>{t('settingsIntro')}</p>
    </div>
  </header>

  {#if loading}
    <p role="status" class="state-panel">{t('loadingSettings')}</p>
  {:else if loadError || !settings || !draft}
    <div class="state-panel state-panel-error" role="alert">
      <h2>{t('settingsLoadError')}</h2>
      <p class="error-detail">{loadError}</p>
      <p>{t('settingsRepairHelp')}</p>
      <button on:click={onRetry}>{t('reloadSettings')}</button>
    </div>
  {:else}
    <form on:submit|preventDefault={save}>
      <fieldset disabled={saving || downloading} class="settings-section">
        <legend>{t('appearance')}</legend>
        <div class="field-grid">
          <label>{t('language')}
            <select bind:value={draft.locale}>
              <option value="zh-CN">简体中文</option>
              <option value="en-US">English (US)</option>
            </select>
          </label>
          <label>{t('theme')}
            <select bind:value={draft.theme}>
              <option value="system">{t('system')}</option>
              <option value="light">{t('light')}</option>
              <option value="dark">{t('dark')}</option>
            </select>
          </label>
          <div class="field full-width">
            <label for="accent">{t('accent')}</label>
            <div class="inline-controls accent-controls">
              <input
                type="color"
                class="color-swatch"
                aria-label={t('accentColorPicker')}
                value={accentPickerValue}
                on:input={event => { if (draft) draft.accent_hex = event.currentTarget.value.toUpperCase() }}
              />
              <input id="accent" class="mono-input" bind:value={draft.accent_hex} placeholder="#RRGGBB" spellcheck="false" aria-describedby="accent-help" />
              <button type="button" on:click={() => { if (draft) draft.accent_hex = '' }}>{t('resetAccent')}</button>
            </div>
            <div class="accent-preview" aria-label={t('accentPreview')}>
              <div class="progress-track">
                <div class="progress-fill" style={`--progress: 0.64; background: ${previewAccentColor};`}></div>
              </div>
              <span class="progress-pct">64%</span>
            </div>
            <p class="hint" id="accent-help">{t('accentHelp')}</p>
          </div>
          <div class="field full-width">
            <label for="font-family">{t('font')}</label>
            <select id="font-family" bind:value={draft.font_family} aria-describedby="font-help">
              <option value="">{t('systemFont')}</option>
              {#if draft.font_family && !fonts.includes(draft.font_family)}
                <option value={draft.font_family}>{draft.font_family} ({t('fontUnavailable')})</option>
              {/if}
              {#each fonts as family}<option value={family}>{family}</option>{/each}
            </select>
            <p class="hint" id="font-help">{t('fontHelp')}</p>
          </div>
        </div>
        {#if fontError}<p role="status" class="inline-banner inline-banner-warning">{t('fontError')} <span class="error-detail">{fontError}</span></p>{/if}
      </fieldset>

      <fieldset disabled={saving || downloading} class="settings-section">
        <legend>{t('processing')}</legend>
        <div class="field-grid">
          <div class="field full-width">
            <label for="ffmpeg-path">{t('ffmpegPath')}</label>
            <div class="inline-controls">
              <input id="ffmpeg-path" class="mono-input" bind:value={draft.ffmpeg_path} spellcheck="false" aria-describedby="ffmpeg-help" />
              <button type="button" disabled={browsing} on:click={browseFFmpeg}>{t('browse')}</button>
            </div>
            <p class="hint" id="ffmpeg-help">{t('ffmpegHelp')}</p>
          </div>
          <div class="field">
            <label for="concurrency">{t('concurrency')}</label>
            <input
              id="concurrency"
              type="number"
              min="1"
              max={maxConcurrency ?? undefined}
              step="1"
              required
              bind:value={draft.max_concurrent_jobs}
              on:wheel={preventWheelNumber}
              aria-describedby="concurrency-help"
            />
            <p class="hint" id="concurrency-help">
              {maxConcurrency !== null ? t('concurrencyMaxHelp', { max: maxConcurrency }) : t('concurrencyHelp')}
            </p>
          </div>
          <div class="field field-align-top">
            <label class="check-field check-field-aligned">
              <input type="checkbox" bind:checked={draft.prevent_sleep} />
              <span>{t('preventSleep')}</span>
            </label>
          </div>
        </div>
        <p role="status" class="status-note">{sleepStatusLabel}</p>
      </fieldset>

      <fieldset disabled={saving || downloading || checking} class="settings-section">
        <legend>{t('updates')}</legend>
        <p class="section-description">{t('updateHelp')}</p>
        <div class="field-grid">
          <label>{t('updateSource')}
            <select bind:value={draft.update_source}>
              <option value="github">{t('github')}</option>
              <option value="mirror">{t('mirror')}</option>
            </select>
          </label>
          {#if draft.update_source === 'mirror'}
            <label>{t('mirrorURL')}
              <input class="mono-input" type="url" bind:value={draft.update_mirror_url} placeholder="https://" required />
            </label>
          {/if}
        </div>
        <div class="button-row">
          <button type="button" on:click={() => { if (draft) { draft.update_source = 'github'; draft.update_mirror_url = '' } }}>
            {t('resetUpdateSource')}
          </button>
        </div>
        <label class="check-field"><input type="checkbox" bind:checked={draft.auto_check_updates} /><span>{t('autoUpdates')}</span></label>
        {#if sourceDirty}<p class="hint">{t('saveSourceFirst')}</p>{/if}
        <div class="button-row">
          <button type="button" disabled={checking || sourceDirty} on:click={checkUpdate}>
            {checking ? t('checkingUpdate') : t('checkUpdate')}
          </button>
          {#if canDownload && !sourceDirty}
            <button type="button" disabled={checking} on:click={promptDownloadConfirm}>{t('downloadUpdate')}</button>
          {/if}
        </div>
        <div class="version-info">
          {#if currentVersion}<p>{t('currentVersion', { version: currentVersion })}</p>{/if}
          {#if versionError}<p role="status" class="error-detail">{versionError}</p>{/if}
          {#if availableRelease && !sourceDirty}
            <p role="status">
              {t('latestVersion', { version: availableRelease.version })}{versionComparison !== null && versionComparison <= 0 ? ` ${t('upToDate')}` : ''}
            </p>
          {/if}
          {#if automaticUpdateError}<p role="status" class="error-detail">{automaticUpdateError}</p>{/if}
        </div>
      </fieldset>

      {#if confirmDownload && availableRelease && canDownload && !sourceDirty}
        <div class="confirmation" role="group" aria-labelledby="update-confirmation" tabindex="-1" bind:this={confirmationEl}>
          <p id="update-confirmation">{t('confirmUpdate', { version: availableRelease.version })}</p>
          <div class="button-row">
            <button class="strong" type="button" on:click={downloadUpdate}>{t('confirmDownload')}</button>
            <button type="button" on:click={() => confirmDownload = false}>{t('cancel')}</button>
          </div>
        </div>
      {/if}

      {#if downloading}<p role="status" class="message">{t('downloadingUpdate')}</p>{/if}
      {#if error}<p role="alert" class="message message-error error-detail">{error}</p>{/if}
      {#if notice}<p role="status" class="message message-success">{notice}</p>{/if}

      <div class="settings-footer" class:settings-footer-dirty={dirty}>
        {#if dirty}
          <span class="dirty-indicator">{t('unsavedChanges')}</span>
        {/if}
        <div class="button-row">
          {#if dirty}
            <button type="button" disabled={saving || downloading} on:click={discard}>{t('discardChanges')}</button>
          {/if}
          <button class="strong" type="submit" disabled={saving || downloading}>{saving ? t('saving') : t('saveSettings')}</button>
        </div>
      </div>
    </form>
  {/if}
</section>
