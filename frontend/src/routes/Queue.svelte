<script lang="ts">
  import { onMount, tick } from 'svelte'
  import { flip } from 'svelte/animate'
  import { fade } from 'svelte/transition'
  import { api, errorText, subscribeFiles, subscribeJobs, subscribeQueueStatus } from '../lib/api'
  import { translator } from '../lib/i18n'
  import { parseEncoderOptions } from '../lib/encoder-options'
  import {
    RESOLUTION_PRESETS,
    applyAudioBitrate,
    applyQualityTier,
    cleanInputPath,
    defaultConcatOutput,
    defaultOutput,
    detectAudioBitrate,
    detectQualityTier,
    fileName,
    formatBytes,
    formatCompressionDelta,
    formatContainerLabel,
    formatElapsedMs,
    formatTime,
    incompatibleInputs,
    isLocalPath,
    makeSpec,
    middleTruncate,
    parentDirectory,
    pathKey,
    progressPercent,
    qualityParamForEncoder,
    replaceOutputDirectory,
    validateConversion,
  } from '../lib/queue'
  import type { ConversionOptions, QualityTier } from '../lib/queue'
  import type {
    Job,
    JobSpec,
    JobState,
    JobsSummary,
    Locale,
    MediaStream,
    Profile,
    Progress,
    QueueStatus,
    SourceFile,
    ToastKind,
  } from '../lib/types'
  import {
    concatSubtitleModesAllowed,
    encoderFamily,
    findCounterpartEncoder,
    formatBackendName,
    formatEncoderLabel,
    hardwareBackends,
    isHardwareEncoder,
    subtitleSupported,
    supportedProfile,
  } from '../lib/capabilities'
  import type { Capabilities } from '../lib/capabilities'

  export let locale: Locale
  export let configurationRevision = 0
  export let blocked = false
  export let isVisible = true
  export let sleepStatusError = ''
  export let onJobsSummary: ((summary: JobsSummary) => void) | undefined = undefined
  export let onToast: ((kind: ToastKind, message: string) => void) | undefined = undefined
  export let onFilesDropped: ((count: number) => void) | undefined = undefined

  type OverwriteDecision = 'replace' | 'replaceAll' | 'skip' | 'cancel'
  type JobFilter = 'all' | 'active' | 'queued' | 'completed' | 'failed'

  const EMPTY_FORMAT_PILLS = ['MP4', 'MKV', 'MOV', 'WebM', 'MP3', 'AAC', 'FLAC'] as const
  const QUICK_AUDIO_PRESET_IDS = ['audio-aac', 'audio-mp3', 'audio-flac'] as const
  const QUALITY_TIERS: readonly QualityTier[] = ['high', 'balanced', 'compact']
  const AUDIO_BITRATE_PRESETS = ['128k', '192k', '320k'] as const
  const LOSSY_AUDIO_ENCODERS = new Set(['aac', 'libfdk_aac', 'aac_at', 'libopus', 'libmp3lame', 'libvorbis', 'ac3', 'eac3'])

  let sources: SourceFile[] = []
  let jobs: Job[] = []
  let profiles: Profile[] = []
  let capabilities: Capabilities | null = null
  let draftProfile: Profile | null = null
  let profileID = ''
  let queueStatus: QueueStatus = { started: false, paused: false }
  let jobFilter: JobFilter = 'all'
  let loading = true
  let profilesLoading = true
  let loadError = ''
  let profileError = ''
  let error = ''
  let notice = ''
  let picking = false
  let pathEditor = false
  let pathText = ''
  let enqueueing = false
  let starting = false
  let pausing = false
  let retryingFailed = false
  let clearingFinished = false
  let cancellingAll = false
  let deletingProfile = false
  let busyJobs = new Set<string>()
  let cancellingJobs = new Set<string>()
  let retryingSingleJobs = new Set<string>()
  let retriedJobIds = new Set<string>()
  let batchRetryTransitionedIds: Set<string> | null = null
  let profileName = ''
  let videoOptionsText = ''
  let audioOptionsText = ''
  let savingProfile = false
  let mode: JobSpec['mode'] = 'individual'
  let concatOutput = ''
  let videoStream: number | null = null
  let audioStreams: number[] = []
  let subtitleStream: number | null = null
  let subtitleMode: JobSpec['subtitleMode'] = 'none'
  let trimStart = 0
  let trimEnd = 0
  let cropEnabled = false
  let crop = { x: 0, y: 0, width: 0, height: 0 }
  let width = 0
  let height = 0
  let frameRate = ''
  let deinterlace = false
  let hardwareDecode = 'auto'
  let openStreams = false
  let openFilters = false
  let openOptions = false
  let sleepWarningDismissed = false
  let overwritePrompt: { path: string; remaining: number; resolve: (decision: OverwriteDecision) => void } | null = null
  let overwriteDialogEl: HTMLDivElement | null = null

  let live = true
  let reducedMotion = false
  let receivedQueueStatusEvent = false
  let loadQueueGen = 0
  let loadProfilesGen = 0
  let nextProbeToken = 0
  let prevConfigurationRevision = configurationRevision
  let bufferedJobs = new Map<string, Job>()
  let bufferedProgress = new Map<string, Progress>()
  let pendingProgress = new Map<string, Progress>()
  let progressFrame: number | null = null
  let pendingDrops: string[] = []
  let lastSummaryKey = ''

  const hasGetQueueStatus = typeof api.getQueueStatus === 'function'
  const hasPauseQueue = typeof api.pauseQueue === 'function'
  const hasRetryFailed = typeof api.retryFailedJobs === 'function'
  const hasDeleteProfile = typeof api.deleteProfile === 'function'
  const hasRetryJob = typeof api.retryJob === 'function'
  const hasCancelAll = typeof api.cancelAllJobs === 'function'
  const hasClearFinished = typeof api.clearFinishedJobs === 'function'
  const hasSelectOutputDir = typeof api.selectOutputDirectory === 'function'
  const hasSelectOutputFile = typeof api.selectOutputFile === 'function'
  const hasRevealInFolder = typeof api.revealInFolder === 'function'

  $: if (configurationRevision > 0 && configurationRevision !== prevConfigurationRevision) {
    prevConfigurationRevision = configurationRevision
    void loadProfiles()
  }

  $: if (!sleepStatusError) sleepWarningDismissed = false

  $: t = translator(locale)

  function displayProfileName(item: Profile): string {
    const key = ({
      'mp4-h264-aac': 'presetH264',
      'mp4-hevc-aac': 'presetHevc',
      'webm-vp9-opus': 'presetVp9',
      'audio-mp3': 'presetMp3',
      'audio-aac': 'presetAac',
      'audio-flac': 'presetFlac',
    } as const)[item.id]
    return key ? t(key) : item.name
  }

  function stateRank(state: JobState): number {
    switch (state) {
      case 'queued': return 0
      case 'probing': return 1
      case 'running': return 2
      default: return 3
    }
  }

  function isTerminalState(state: JobState): boolean {
    return state === 'completed' || state === 'failed' || state === 'cancelled'
  }

  function mergeJob(existing: Job | undefined, incoming: Job, allowRetryReset = false): Job {
    if (!existing) return incoming
    if (allowRetryReset && (existing.state === 'failed' || existing.state === 'cancelled')) {
      return incoming
    }
    if (isTerminalState(existing.state)) {
      return existing
    }
    if (stateRank(incoming.state) < stateRank(existing.state)) {
      return existing
    }
    return incoming
  }

  function generateProfileId(): string {
    if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
      return `custom-${crypto.randomUUID()}`
    }
    const bytes = new Uint8Array(16)
    if (typeof crypto !== 'undefined' && typeof crypto.getRandomValues === 'function') {
      crypto.getRandomValues(bytes)
    } else {
      for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
    }
    bytes[6] = (bytes[6] & 0x0f) | 0x40
    bytes[8] = (bytes[8] & 0x3f) | 0x80
    const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
    return `custom-${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
  }

  function scheduleProgressFlush() {
    if (progressFrame !== null) return
    const flush = () => {
      progressFrame = null
      if (!live || pendingProgress.size === 0) return
      const batch = pendingProgress
      pendingProgress = new Map()
      let changed = false
      const next = jobs.map(item => {
        const update = batch.get(item.id)
        if (!update || item.state !== 'running') return item
        changed = true
        return { ...item, progress: update }
      })
      if (changed) jobs = next
    }
    if (typeof requestAnimationFrame === 'function') {
      progressFrame = requestAnimationFrame(flush)
    } else {
      progressFrame = window.setTimeout(flush, 16) as unknown as number
    }
  }

  function formatOptionsMap(map: Record<string, string> | undefined): string {
    return Object.entries(map || {}).map(([key, value]) => `${key}=${value}`).join('\n')
  }

  function countOptionLines(text: string): number {
    return text.split(/\r?\n/).filter(line => line.trim().length > 0).length
  }

  function isAudioOnlySource(source: SourceFile): boolean {
    return !!source.info && !source.info.streams.some(stream => stream.type === 'video') && source.info.streams.some(stream => stream.type === 'audio')
  }

  function sourceResolution(source: SourceFile): string {
    const video = source.info?.streams.find(stream => stream.type === 'video' && stream.width && stream.height)
    return video ? `${video.width}×${video.height}` : ''
  }

  function isAudioOnlyJob(item: Job): boolean {
    return !item.spec.profile.video_encoder && !!item.spec.profile.audio_encoder
  }

  function qualityTierLabel(tier: QualityTier): string {
    return tier === 'high' ? t('qualityHigh') : tier === 'balanced' ? t('qualityBalanced') : t('qualityCompact')
  }

  $: showEmpty = !loading && !loadError && !sources.length && !jobs.length
  $: profile = draftProfile || profiles.find(item => item.id === profileID)
  $: readySources = sources.filter(source => source.state === 'ready' && source.info)
  $: streamList = sources.find(source => source.info)?.info?.streams ?? []
  $: options = {
    mode, profile, videoStream, audioStreams, subtitleStream, subtitleMode,
    trimStart, trimEnd, cropEnabled, crop, width, height, frameRate, deinterlace, hardwareDecode, concatOutput,
  } satisfies ConversionOptions
  $: ready = sources.length > 0 && sources.every(source => source.state === 'ready')
  $: supportedSetup = !!profile && !!capabilities && supportedProfile(profile, capabilities)
  $: queuedCount = jobs.filter(job => job.state === 'queued').length
  $: activeCount = jobs.filter(job => job.state === 'running' || job.state === 'probing').length
  $: completedCount = jobs.filter(job => job.state === 'completed').length
  $: failedCount = jobs.filter(job => job.state === 'failed').length
  $: finishedCount = jobs.filter(job => isTerminalState(job.state)).length
  $: if (jobs.length <= 1 && jobFilter !== 'all') jobFilter = 'all'
  $: filteredJobs = jobs.filter(item => {
    switch (jobFilter) {
      case 'active': return item.state === 'running' || item.state === 'probing'
      case 'queued': return item.state === 'queued'
      case 'completed': return item.state === 'completed'
      case 'failed': return item.state === 'failed'
      default: return true
    }
  })
  $: batchProgress = (() => {
    if (jobs.length <= 1 || (activeCount === 0 && completedCount === 0)) return null
    let units = 0
    for (const item of jobs) {
      if (item.state === 'completed') units += 1
      else if (item.state === 'running' && (item.progress?.totalDuration || 0) > 0) {
        units += progressPercent(item.progress.outTime, item.progress.totalDuration) / 100
      }
    }
    return {
      completed: completedCount,
      total: jobs.length,
      percent: Math.max(0, Math.min(100, (units / jobs.length) * 100)),
    }
  })()
  $: totalSourcesSize = readySources.reduce((sum, source) => sum + (source.info?.sizeBytes || 0), 0)
  $: totalSourcesDuration = readySources.reduce((sum, source) => sum + (source.info?.durationSeconds || 0), 0)
  $: hwVideoEncoders = capabilities ? capabilities.videoEncoders.filter(encoder => encoder.hardware) : []
  $: swVideoEncoders = capabilities ? capabilities.videoEncoders.filter(encoder => !encoder.hardware) : []
  $: hwAudioEncoders = capabilities ? capabilities.audioEncoders.filter(encoder => encoder.hardware) : []
  $: swAudioEncoders = capabilities ? capabilities.audioEncoders.filter(encoder => !encoder.hardware) : []
  $: detectedHwBackends = capabilities
    ? [...new Set([
        ...capabilities.videoEncoders.filter(encoder => encoder.hardware && encoder.backend).map(encoder => encoder.backend),
        ...capabilities.audioEncoders.filter(encoder => encoder.hardware && encoder.backend).map(encoder => encoder.backend),
        ...capabilities.hardwareDecoders.filter(decoder => decoder.backend).map(decoder => decoder.backend),
      ])].map(formatBackendName)
    : []
  $: videoEncoderNames = capabilities ? ['', 'copy', ...capabilities.videoEncoders.map(encoder => encoder.name)] : []
  $: audioEncoderNames = capabilities ? ['', 'copy', ...capabilities.audioEncoders.map(encoder => encoder.name)] : []
  $: containers = capabilities?.containers ?? []
  $: decoderBackends = capabilities ? hardwareBackends(readySources, videoStream, capabilities) : []
  $: concatSubtitleAllowed = concatSubtitleModesAllowed(mode, capabilities)
  $: subtitleCopyAllowed = concatSubtitleAllowed && subtitleSupported(readySources, subtitleStream, capabilities?.subtitleCopy[profile?.container || ''] ?? [])
  $: subtitleBurnAllowed = concatSubtitleAllowed && !!profile?.video_encoder && profile.video_encoder !== 'copy' && subtitleSupported(readySources, subtitleStream, capabilities?.subtitleBurn ?? [])
  $: incompatiblePaths = mode === 'concatenate' ? incompatibleInputs(sources, options) : new Set<string>()
  $: allAudioOnly = ready && readySources.length > 0 && readySources.every(source => !source.info?.streams.some(stream => stream.type === 'video'))
  $: quickAudioProfiles = QUICK_AUDIO_PRESET_IDS
    .map(id => profiles.find(item => item.id === id))
    .filter((item): item is Profile => Boolean(item))
  $: videoCopySelected = profile?.video_encoder === 'copy'
  $: isCustomDeletable = hasDeleteProfile && !draftProfile && profileID.startsWith('custom-')
  $: activeQualitySpec = profile?.video_encoder && profile.video_encoder !== 'copy'
    ? qualityParamForEncoder(profile.video_encoder)
    : null
  $: activeQualityTier = activeQualitySpec && profile?.video_encoder
    ? detectQualityTier(profile.video_encoder, videoOptionsText)
    : null
  $: showAudioBitrateChips = !!profile?.audio_encoder && LOSSY_AUDIO_ENCODERS.has(profile.audio_encoder.toLowerCase())
  $: activeAudioBitrate = showAudioBitrateChips ? detectAudioBitrate(audioOptionsText) : null
  $: videoCounterpart = profile?.video_encoder
    ? findCounterpartEncoder(profile.video_encoder, capabilities)
    : null
  $: activeResolutionPreset = RESOLUTION_PRESETS.find(
    preset => Number(width) === preset.width && Number(height) === preset.height
  )?.id ?? null

  $: activeStreamsCount =
    (videoStream !== null ? 1 : 0) +
    audioStreams.length +
    (subtitleMode !== 'none' && subtitleStream !== null ? 1 : 0)
  $: activeFiltersCount =
    (Number(trimStart) > 0 ? 1 : 0) +
    (Number(trimEnd) > 0 ? 1 : 0) +
    (cropEnabled ? 1 : 0) +
    (Number(width) !== 0 || Number(height) !== 0 ? 1 : 0) +
    (frameRate.trim() ? 1 : 0) +
    (deinterlace ? 1 : 0)
  $: activeOptionsCount =
    (profile?.video_encoder && profile.video_encoder !== 'copy' ? countOptionLines(videoOptionsText) : 0) +
    (profile?.audio_encoder && profile.audio_encoder !== 'copy' ? countOptionLines(audioOptionsText) : 0)

  // Prune stale stream selections whenever inspected streamList changes
  $: if (ready && sources.length > 0) {
    if (videoStream !== null && !streamList.some(stream => stream.type === 'video' && stream.index === videoStream)) {
      videoStream = null
    }
    if (audioStreams.length > 0) {
      const validAudio = audioStreams.filter(index => streamList.some(stream => stream.type === 'audio' && stream.index === index))
      if (validAudio.length !== audioStreams.length) audioStreams = validAudio
    }
    if (subtitleStream !== null && !streamList.some(stream => stream.type === 'subtitle' && stream.index === subtitleStream)) {
      subtitleStream = null
      subtitleMode = 'none'
    }
  }

  // Keep subtitleMode valid whenever container, encoder, mode, or subtitle stream changes
  $: if (sources.length === 0 || ready) {
    if (subtitleMode === 'copy' && !subtitleCopyAllowed) subtitleMode = 'none'
    if (subtitleMode === 'burn' && !subtitleBurnAllowed) subtitleMode = 'none'
  }

  // Auto-populate concatOutput from first source
  $: if (sources.length > 0 && !concatOutput && profile?.container) {
    concatOutput = defaultConcatOutput(sources[0].path, profile.container)
  }

  // Report live queue summary to App shell (tab badge & window title)
  $: {
    const runningWithDuration = jobs.filter(item => item.state === 'running' && (item.progress?.totalDuration || 0) > 0)
    const avgProgress = runningWithDuration.length > 0
      ? runningWithDuration.reduce((sum, item) => sum + progressPercent(item.progress.outTime, item.progress.totalDuration), 0) / runningWithDuration.length
      : null
    const rounded = avgProgress === null ? null : Math.round(avgProgress)
    const summaryKey = `${activeCount}:${queuedCount}:${rounded}`
    if (onJobsSummary && summaryKey !== lastSummaryKey) {
      lastSummaryKey = summaryKey
      onJobsSummary({ active: activeCount, queued: queuedCount, progressPercent: rounded })
    }
  }

  onMount(() => {
    live = true
    const motionQuery = typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(prefers-reduced-motion: reduce)')
      : null
    reducedMotion = motionQuery?.matches ?? false
    const onMotionChange = (event: MediaQueryListEvent) => { reducedMotion = event.matches }
    motionQuery?.addEventListener('change', onMotionChange)

    const stopJobs = subscribeJobs(incoming => {
      if (loading) {
        const allowRetry = retriedJobIds.has(incoming.id)
        if (allowRetry && !isTerminalState(incoming.state)) {
          retriedJobIds = new Set([...retriedJobIds].filter(id => id !== incoming.id))
        }
        bufferedJobs.set(incoming.id, mergeJob(bufferedJobs.get(incoming.id), incoming, allowRetry))
        return
      }
      const allowRetry = retriedJobIds.has(incoming.id)
      if (allowRetry && !isTerminalState(incoming.state)) {
        retriedJobIds = new Set([...retriedJobIds].filter(id => id !== incoming.id))
        batchRetryTransitionedIds?.add(incoming.id)
      }
      if (isTerminalState(incoming.state) && cancellingJobs.has(incoming.id)) {
        cancellingJobs = new Set([...cancellingJobs].filter(id => id !== incoming.id))
      }
      jobs = jobs.some(item => item.id === incoming.id)
        ? jobs.map(item => item.id === incoming.id ? mergeJob(item, incoming, allowRetry) : item)
        : [...jobs, incoming]
    }, (id, progress) => {
      if (loading) {
        bufferedProgress.set(id, progress)
        return
      }
      pendingProgress.set(id, progress)
      scheduleProgressFlush()
    })

    const stopFiles = subscribeFiles(paths => {
      if (blocked || !Array.isArray(paths) || paths.length === 0) return
      void addPaths(paths, true)
    })

    const stopQueueStatus = typeof subscribeQueueStatus === 'function'
      ? subscribeQueueStatus(status => {
          receivedQueueStatusEvent = true
          queueStatus = status
        })
      : () => {}

    if (hasGetQueueStatus) {
      void api.getQueueStatus().then(status => {
        if (live && !receivedQueueStatusEvent) queueStatus = status
      }).catch(() => {})
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if (!isVisible) return
      if (event.key === 'Escape') {
        if (overwritePrompt) {
          event.preventDefault()
          resolveOverwrite('cancel')
        } else if (pathEditor) {
          event.preventDefault()
          pathEditor = false
        }
        return
      }
      if (overwritePrompt) return
      const mod = event.metaKey || event.ctrlKey
      if (mod && event.key.toLowerCase() === 'o') {
        if (!blocked && !picking && !enqueueing) {
          event.preventDefault()
          void openFiles()
        }
      } else if (mod && event.key === 'Enter') {
        if (!blocked && !profilesLoading && ready && supportedSetup && !enqueueing) {
          event.preventDefault()
          void enqueue(true)
        }
      }
    }
    window.addEventListener('keydown', onKeyDown)

    void loadQueue()
    void loadProfiles()

    return () => {
      live = false
      if (progressFrame !== null && typeof cancelAnimationFrame === 'function') {
        cancelAnimationFrame(progressFrame)
      }
      motionQuery?.removeEventListener('change', onMotionChange)
      window.removeEventListener('keydown', onKeyDown)
      stopJobs()
      stopFiles()
      stopQueueStatus()
    }
  })

  function resetSourceScopedSelections() {
    videoStream = null
    audioStreams = []
    subtitleStream = null
    subtitleMode = 'none'
    concatOutput = ''
    trimStart = 0
    trimEnd = 0
    cropEnabled = false
    crop = { x: 0, y: 0, width: 0, height: 0 }
  }

  function resetFilters() {
    trimStart = 0
    trimEnd = 0
    cropEnabled = false
    crop = { x: 0, y: 0, width: 0, height: 0 }
    width = 0
    height = 0
    frameRate = ''
    deinterlace = false
  }

  function selectQualityTier(tier: QualityTier) {
    if (!profile?.video_encoder || !activeQualitySpec) return
    videoOptionsText = applyQualityTier(profile.video_encoder, videoOptionsText, tier)
  }

  function selectAudioBitrate(bitrate: string) {
    audioOptionsText = applyAudioBitrate(audioOptionsText, bitrate)
  }

  function selectResolutionPreset(presetWidth: number, presetHeight: number) {
    width = presetWidth
    height = presetHeight
  }

  function switchVideoCounterpart() {
    if (!videoCounterpart) return
    chooseCapability('video_encoder', videoCounterpart.name)
  }

  async function loadQueue() {
    const gen = ++loadQueueGen
    loading = true
    loadError = ''
    bufferedJobs = new Map()
    bufferedProgress = new Map()
    try {
      const loaded = await api.getJobs()
      if (!live || gen !== loadQueueGen) return
      const seen = new Set<string>()
      const merged: Job[] = loaded.map(item => {
        seen.add(item.id)
        let current = item
        const buffered = bufferedJobs.get(item.id)
        if (buffered) current = mergeJob(current, buffered)
        const prog = bufferedProgress.get(item.id)
        if (prog && current.state === 'running') current = { ...current, progress: prog }
        return current
      })
      for (const [id, buffered] of bufferedJobs) {
        if (seen.has(id)) continue
        const prog = bufferedProgress.get(id)
        merged.push(prog && buffered.state === 'running' ? { ...buffered, progress: prog } : buffered)
      }
      jobs = merged
    } catch (cause) {
      if (live && gen === loadQueueGen) loadError = errorText(cause)
    } finally {
      if (live && gen === loadQueueGen) {
        loading = false
        bufferedJobs = new Map()
        bufferedProgress = new Map()
      }
    }
  }

  function seedFallbackProfile(detected: Capabilities): Profile | null {
    const container = detected.containers[0]
    if (!container) return null
    const video = detected.videoEncoders[0]?.name ?? ''
    const audio = detected.audioEncoders[0]?.name ?? ''
    if (!video && !audio) return null
    return {
      id: '',
      name: t('customSetup'),
      container,
      video_encoder: video,
      audio_encoder: audio,
      video_options: {},
      audio_options: {},
    }
  }

  async function loadProfiles() {
    const gen = ++loadProfilesGen
    profilesLoading = true
    profileError = ''
    const selected = profile
    try {
      const [loaded, detected] = await Promise.all([api.listProfiles(), api.getCapabilities()])
      if (!live || gen !== loadProfilesGen) return
      capabilities = detected
      profiles = loaded.filter(item => supportedProfile(item, detected))
      if (selected && !supportedProfile(selected, detected)) {
        draftProfile = selected
        profileID = ''
        profileError = t('profileUnavailable')
      } else if (selected) {
        const matched = selected.id ? profiles.find(item => item.id === selected.id) : undefined
        if (matched) {
          profileID = matched.id
          draftProfile = null
        }
        profileError = ''
      } else if (profiles.length > 0) {
        chooseProfile(profiles[0].id)
      } else {
        const fallback = seedFallbackProfile(detected)
        if (fallback) chooseProfile('', fallback)
        else {
          profileID = ''
          draftProfile = null
        }
      }
    } catch (cause) {
      if (live && gen === loadProfilesGen) {
        profileError = errorText(cause)
        capabilities = null
        profiles = []
        draftProfile = selected || null
        profileID = ''
      }
    } finally {
      if (live && gen === loadProfilesGen) profilesLoading = false
    }
  }

  function chooseProfile(id: string, override?: Profile, preserveOptions = { video: false, audio: false }) {
    const previous = profile
    const next = override || profiles.find(item => item.id === id)
    profileID = id
    draftProfile = override || null
    if (!next) return
    if (capabilities && supportedProfile(next, capabilities)) profileError = ''
    if (!preserveOptions.video) {
      videoOptionsText = next.video_encoder && next.video_encoder !== 'copy' ? formatOptionsMap(next.video_options) : ''
    }
    if (!preserveOptions.audio) {
      audioOptionsText = next.audio_encoder && next.audio_encoder !== 'copy' ? formatOptionsMap(next.audio_options) : ''
    }
    sources = sources.map(source =>
      !source.output || (previous && source.output === defaultOutput(source.path, previous.container))
        ? { ...source, output: defaultOutput(source.path, next.container) }
        : source
    )
    if (sources.length > 0 && (!concatOutput || (previous && concatOutput === defaultConcatOutput(sources[0].path, previous.container)))) {
      concatOutput = defaultConcatOutput(sources[0].path, next.container)
    }
    if (!next.video_encoder) {
      videoStream = null
      subtitleMode = 'none'
      subtitleStream = null
      cropEnabled = false
      width = 0
      height = 0
      frameRate = ''
      deinterlace = false
    } else if (next.video_encoder === 'copy') {
      cropEnabled = false
      width = 0
      height = 0
      frameRate = ''
      deinterlace = false
      if (subtitleMode === 'burn') subtitleMode = 'none'
    }
    if (!next.audio_encoder) audioStreams = []
  }

  function chooseCapability(field: 'container' | 'video_encoder' | 'audio_encoder', value: string) {
    if (!profile) return
    const currentVideoOpts = profile.video_encoder && profile.video_encoder !== 'copy'
      ? (parseEncoderOptions(videoOptionsText) ?? profile.video_options)
      : {}
    const currentAudioOpts = profile.audio_encoder && profile.audio_encoder !== 'copy'
      ? (parseEncoderOptions(audioOptionsText) ?? profile.audio_options)
      : {}

    if (field === 'container') {
      chooseProfile('', {
        ...profile,
        container: value,
        id: '',
        name: t('customSetup'),
        video_options: currentVideoOpts,
        audio_options: currentAudioOpts,
      }, { video: true, audio: true })
      return
    }

    if (field === 'video_encoder') {
      const sameFamily = encoderFamily(profile.video_encoder) === encoderFamily(value)
      const clearVideo = !value || value === 'copy' || !sameFamily
      chooseProfile('', {
        ...profile,
        video_encoder: value,
        id: '',
        name: t('customSetup'),
        video_options: clearVideo ? {} : currentVideoOpts,
        audio_options: currentAudioOpts,
      }, { video: !clearVideo, audio: true })
      return
    }

    const sameFamily = encoderFamily(profile.audio_encoder) === encoderFamily(value)
    const clearAudio = !value || value === 'copy' || !sameFamily
    chooseProfile('', {
      ...profile,
      audio_encoder: value,
      id: '',
      name: t('customSetup'),
      video_options: currentVideoOpts,
      audio_options: clearAudio ? {} : currentAudioOpts,
    }, { video: true, audio: !clearAudio })
  }

  async function openFiles() {
    if (blocked || picking || enqueueing) return
    picking = true
    error = ''
    try {
      const selected = await api.selectFiles()
      if (Array.isArray(selected) && selected.length > 0) {
        await addPaths(selected)
      }
    } catch (cause) {
      pathEditor = true
      error = `${t('filePickerError')} ${errorText(cause)}`
    } finally {
      picking = false
    }
  }

  async function inspect(path: string, token?: number) {
    const existing = sources.find(source => source.path === path)
    if (!existing) return
    const activeToken = token ?? ++nextProbeToken
    sources = sources.map(source =>
      source.path === path ? { ...source, state: 'probing', error: '', probeToken: activeToken } : source
    )
    try {
      const info = await api.probeFile(path)
      if (!live) return
      sources = sources.map(source =>
        source.path === path && source.probeToken === activeToken ? { ...source, state: 'ready', info } : source
      )
    } catch (cause) {
      if (!live) return
      sources = sources.map(source =>
        source.path === path && source.probeToken === activeToken ? { ...source, state: 'error', error: errorText(cause) } : source
      )
    }
  }

  async function probeWithConcurrency(entries: Array<{ path: string; token: number }>, limit = 4) {
    let cursor = 0
    const workers = Array.from({ length: Math.min(limit, entries.length) }, async () => {
      while (cursor < entries.length && live) {
        const entry = entries[cursor++]
        await inspect(entry.path, entry.token)
      }
    })
    await Promise.all(workers)
  }

  async function addPaths(paths: string[], fromDrop = false) {
    if (!Array.isArray(paths) || blocked) return
    if (enqueueing) {
      pendingDrops = [...pendingDrops, ...paths]
      return
    }
    const cleaned = paths.map(cleanInputPath).filter(Boolean)
    if (!cleaned.length) return
    if (cleaned.some(path => !isLocalPath(path))) {
      error = t('invalidPaths')
      return
    }
    const existingKeys = new Set(sources.map(source => pathKey(source.path)))
    const added: Array<{ path: string; token: number }> = []
    for (const path of cleaned) {
      const key = pathKey(path)
      if (existingKeys.has(key)) continue
      existingKeys.add(key)
      added.push({ path, token: ++nextProbeToken })
    }
    if (!added.length) {
      pathText = ''
      pathEditor = false
      return
    }
    const newEntries: SourceFile[] = added.map(({ path, token }) => ({
      path,
      state: 'probing',
      output: profile ? defaultOutput(path, profile.container) : '',
      probeToken: token,
    }))
    sources = [...sources, ...newEntries]
    if (!concatOutput && profile?.container && sources.length > 0) {
      concatOutput = defaultConcatOutput(sources[0].path, profile.container)
    }
    pathText = ''
    pathEditor = false
    error = ''
    notice = ''
    if (fromDrop) onFilesDropped?.(added.length)
    await probeWithConcurrency(added, 4)
  }

  function removeSource(path: string) {
    sources = sources.filter(item => item.path !== path)
    if (sources.length === 0) resetSourceScopedSelections()
  }

  function clearAllSources() {
    if (enqueueing) return
    sources = []
    resetSourceScopedSelections()
    error = ''
    notice = ''
  }

  function moveSource(index: number, direction: number) {
    const target = index + direction
    if (target < 0 || target >= sources.length) return
    const next = [...sources]
    ;[next[index], next[target]] = [next[target], next[index]]
    sources = next
  }

  async function chooseBatchOutputDirectory() {
    if (!hasSelectOutputDir || enqueueing) return
    try {
      const dir = await api.selectOutputDirectory()
      if (!dir) return
      sources = sources.map(source => ({
        ...source,
        output: replaceOutputDirectory(source.output || defaultOutput(source.path, profile?.container || 'mp4'), dir),
      }))
      if (concatOutput) concatOutput = replaceOutputDirectory(concatOutput, dir)
    } catch (cause) {
      error = errorText(cause)
    }
  }

  async function browseSourceOutput(source: SourceFile) {
    if (!hasSelectOutputFile || enqueueing) return
    const current = source.output || defaultOutput(source.path, profile?.container || 'mp4')
    try {
      const chosen = await api.selectOutputFile(parentDirectory(current), fileName(current))
      if (!chosen) return
      sources = sources.map(item => item.path === source.path ? { ...item, output: chosen } : item)
    } catch (cause) {
      error = errorText(cause)
    }
  }

  async function browseConcatOutput() {
    if (!hasSelectOutputFile || enqueueing) return
    const fallback = sources[0] ? defaultConcatOutput(sources[0].path, profile?.container || 'mp4') : ''
    const current = concatOutput || fallback
    try {
      const chosen = await api.selectOutputFile(parentDirectory(current), fileName(current))
      if (chosen) concatOutput = chosen
    } catch (cause) {
      error = errorText(cause)
    }
  }

  function streamLabel(stream: MediaStream): string {
    const sample = stream.sampleRate !== undefined && stream.sampleRate !== '' && Number(stream.sampleRate) > 0
      ? ` · ${stream.sampleRate} Hz`
      : ''
    return `#${stream.index} ${stream.codec}${stream.language ? ` (${stream.language})` : ''}${stream.width ? ` · ${stream.width}×${stream.height}` : ''}${stream.frameRate ? ` · ${stream.frameRate} fps` : ''}${stream.channels ? ` · ${stream.channels} ${t('channels')}` : ''}${sample}`
  }

  function askOverwrite(path: string, remaining: number): Promise<OverwriteDecision> {
    return new Promise(resolve => {
      overwritePrompt = { path, remaining, resolve }
      void tick().then(() => { overwriteDialogEl?.focus() })
    })
  }

  function resolveOverwrite(decision: OverwriteDecision) {
    const activePrompt = overwritePrompt
    overwritePrompt = null
    activePrompt?.resolve(decision)
  }

  function preventWheelNumber(event: WheelEvent) {
    if (document.activeElement === event.currentTarget) {
      event.preventDefault()
    }
  }

  async function enqueue(autoStart = false) {
    if (blocked || enqueueing || profilesLoading) return
    error = ''
    notice = ''
    const hasVideoEnc = !!profile?.video_encoder && profile.video_encoder !== 'copy'
    const hasAudioEnc = !!profile?.audio_encoder && profile.audio_encoder !== 'copy'
    const videoOptions = hasVideoEnc ? parseEncoderOptions(videoOptionsText) : {}
    const audioOptions = hasAudioEnc ? parseEncoderOptions(audioOptionsText) : {}
    if (!videoOptions || !audioOptions) {
      openOptions = true
      error = t('invalidEncoderOptions')
      return
    }
    const snapshotOptions: ConversionOptions = {
      ...options,
      trimStart: Number(trimStart) || 0,
      trimEnd: Number(trimEnd) || 0,
      width: Number(width) || 0,
      height: Number(height) || 0,
      crop: {
        x: Number(crop.x) || 0,
        y: Number(crop.y) || 0,
        width: Number(crop.width) || 0,
        height: Number(crop.height) || 0,
      },
      profile: profile ? { ...profile, video_options: videoOptions, audio_options: audioOptions } : undefined,
    }
    if (!profile || !capabilities || !supportedProfile(profile, capabilities)) {
      error = t('invalidProfile')
      return
    }
    if ((subtitleMode === 'copy' && !subtitleCopyAllowed) || (subtitleMode === 'burn' && !subtitleBurnAllowed)) {
      openStreams = true
      error = t('unsupportedSubtitle')
      return
    }
    if (hardwareDecode.startsWith('backend:') && !decoderBackends.includes(hardwareDecode.slice(8))) {
      error = t('hardwareUnavailable')
      return
    }
    const invalid = validateConversion(sources, snapshotOptions)
    if (invalid) {
      if (invalid.key === 'missingStream' || (invalid.key === 'copyIncompatibleFilters' && subtitleMode === 'burn')) {
        openStreams = true
      } else if (
        invalid.key === 'invalidTrim' ||
        invalid.key === 'invalidDimensions' ||
        invalid.key === 'invalidFPS' ||
        invalid.key === 'copyIncompatibleFilters'
      ) {
        openFilters = true
      } else if (invalid.key === 'invalidEncoderOptions') {
        openOptions = true
      }
      error = t(invalid.key, { path: invalid.path || '' })
      return
    }
    enqueueing = true
    let added = 0
    let replaceAll = false
    const snapshot = [...sources]
    try {
      const groups = mode === 'concatenate' ? [snapshot] : snapshot.map(source => [source])
      for (let i = 0; i < groups.length; i++) {
        const group = groups[i]
        const spec = makeSpec(group, snapshotOptions)
        let job: Job
        try {
          job = await api.addJob(spec)
        } catch (cause) {
          if (!errorText(cause).startsWith('OUTPUT_EXISTS:')) throw cause
          if (!replaceAll) {
            const decision = await askOverwrite(spec.outputPath, groups.length - i)
            if (decision === 'cancel') throw new Error(t('overwriteDeclined'))
            if (decision === 'skip') continue
            if (decision === 'replaceAll') replaceAll = true
          }
          job = await api.addJob({ ...spec, overwriteConfirmed: true })
        }
        jobs = jobs.some(item => item.id === job.id)
          ? jobs.map(item => item.id === job.id ? mergeJob(item, job) : item)
          : [...jobs, job]
        added++
        const completedPaths = new Set(group.map(source => source.path))
        sources = sources.filter(source => !completedPaths.has(source.path))
      }
      if (sources.length === 0) resetSourceScopedSelections()
      if (added > 0) {
        if (autoStart) {
          await api.startQueue()
          queueStatus = { started: true, paused: false }
        }
        notice = t('queueAdded')
        onToast?.('success', t('queueAdded'))
      }
    } catch (cause) {
      error = `${added ? `${t('partialQueue', { count: added })} ` : ''}${errorText(cause)}`
    } finally {
      enqueueing = false
      if (pendingDrops.length > 0 && live) {
        const queuedDrops = pendingDrops
        pendingDrops = []
        void addPaths(queuedDrops, true)
      }
    }
  }

  async function startQueue() {
    if (blocked || starting) return
    starting = true
    error = ''
    notice = ''
    try {
      await api.startQueue()
      queueStatus = { started: true, paused: false }
    } catch (cause) {
      error = errorText(cause)
    } finally {
      starting = false
    }
  }

  async function pauseQueue() {
    if (!hasPauseQueue || blocked || pausing) return
    pausing = true
    error = ''
    notice = ''
    try {
      await api.pauseQueue()
      queueStatus = { started: queueStatus.started || activeCount > 0 || queuedCount > 0, paused: true }
    } catch (cause) {
      error = errorText(cause)
    } finally {
      pausing = false
    }
  }

  async function retryAllFailed() {
    if (!hasRetryFailed || blocked || retryingFailed || retryingSingleJobs.size > 0 || failedCount === 0) return
    retryingFailed = true
    error = ''
    notice = ''
    const failedIds = jobs.filter(item => item.state === 'failed').map(item => item.id)
    const transitioned = new Set<string>()
    batchRetryTransitionedIds = transitioned
    retriedJobIds = new Set([...retriedJobIds, ...failedIds])
    try {
      const count = await api.retryFailedJobs()
      if (!live) return
      if (count > 0) {
        try {
          const refreshed = await api.getJobs()
          if (live && Array.isArray(refreshed)) {
            const refreshedById = new Map(refreshed.map(item => [item.id, item]))
            const next: Job[] = jobs.map(existing => {
              const incoming = refreshedById.get(existing.id)
              if (!incoming) return existing
              if (existing.state === 'running' && incoming.state === 'running') {
                return (existing.progress?.outTime || 0) >= (incoming.progress?.outTime || 0) ? existing : incoming
              }
              if (existing.state === 'failed' && !transitioned.has(existing.id)) {
                if (incoming.state !== 'failed' || incoming.error !== existing.error) {
                  return incoming
                }
              }
              return mergeJob(existing, incoming, false)
            })
            for (const incoming of refreshed) {
              if (!jobs.some(item => item.id === incoming.id)) {
                next.push(incoming)
              }
            }
            jobs = next
          }
        } catch {
          // Best-effort reconciliation; live job:changed events still apply.
        }
        if (!live) return
        const message = t('retriedFailedToast', { count })
        notice = message
        onToast?.('info', message)
      }
    } catch (cause) {
      if (live) error = errorText(cause)
    } finally {
      if (batchRetryTransitionedIds === transitioned) {
        batchRetryTransitionedIds = null
      }
      retriedJobIds = new Set([...retriedJobIds].filter(id => !failedIds.includes(id)))
      retryingFailed = false
    }
  }

  async function cancelAll() {
    if (!hasCancelAll || cancellingAll || activeCount === 0) return
    cancellingAll = true
    error = ''
    const activeIds = jobs.filter(j => j.state === 'running' || j.state === 'probing').map(j => j.id)
    cancellingJobs = new Set([...cancellingJobs, ...activeIds])
    try {
      await api.cancelAllJobs()
      onToast?.('info', t('cancelledAllToast'))
    } catch (cause) {
      cancellingJobs = new Set([...cancellingJobs].filter(id => !activeIds.includes(id)))
      error = errorText(cause)
    } finally {
      cancellingAll = false
    }
  }

  async function clearFinished() {
    if (!hasClearFinished || clearingFinished || finishedCount === 0) return
    clearingFinished = true
    error = ''
    try {
      const removed = await api.clearFinishedJobs()
      jobs = jobs.filter(item => !isTerminalState(item.state))
      onToast?.('info', t('clearedFinishedToast', { count: removed || finishedCount }))
    } catch (cause) {
      error = errorText(cause)
    } finally {
      clearingFinished = false
    }
  }

  async function jobAction(job: Job, action: 'cancel' | 'remove' | 'retry') {
    if (action === 'retry' && (!hasRetryJob || retryingFailed || retryingSingleJobs.has(job.id))) return
    busyJobs = new Set([...busyJobs, job.id])
    if (action === 'retry') {
      retryingSingleJobs = new Set([...retryingSingleJobs, job.id])
    }
    error = ''
    try {
      if (action === 'cancel') {
        cancellingJobs = new Set([...cancellingJobs, job.id])
        await api.cancelJob(job.id)
      } else if (action === 'remove') {
        await api.removeJob(job.id)
        jobs = jobs.filter(item => item.id !== job.id)
      } else if (action === 'retry' && hasRetryJob) {
        retriedJobIds = new Set([...retriedJobIds, job.id])
        const retried = await api.retryJob(job.id)
        const allowRetryReset = retriedJobIds.has(retried.id)
        cancellingJobs = new Set([...cancellingJobs].filter(id => id !== job.id))
        jobs = jobs.some(item => item.id === retried.id)
          ? jobs.map(item => item.id === retried.id ? mergeJob(item, retried, allowRetryReset) : item)
          : [...jobs, retried]
        retriedJobIds = new Set([...retriedJobIds].filter(id => id !== job.id))
        onToast?.('info', t('jobRetried'))
      }
    } catch (cause) {
      if (action === 'cancel') cancellingJobs = new Set([...cancellingJobs].filter(id => id !== job.id))
      if (action === 'retry') retriedJobIds = new Set([...retriedJobIds].filter(id => id !== job.id))
      error = errorText(cause)
    } finally {
      if (action === 'retry') {
        retryingSingleJobs = new Set([...retryingSingleJobs].filter(id => id !== job.id))
      }
      busyJobs = new Set([...busyJobs].filter(id => id !== job.id))
    }
  }

  async function revealOutput(path: string) {
    if (!hasRevealInFolder) return
    error = ''
    try {
      await api.revealInFolder(path)
    } catch (cause) {
      error = errorText(cause)
    }
  }

  async function copyText(text: string, successMessage: string) {
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
        await navigator.clipboard.writeText(text)
      } else {
        const area = document.createElement('textarea')
        area.value = text
        area.setAttribute('readonly', '')
        area.style.position = 'fixed'
        area.style.opacity = '0'
        document.body.appendChild(area)
        area.select()
        document.execCommand('copy')
        document.body.removeChild(area)
      }
      notice = successMessage
      onToast?.('info', successMessage)
    } catch (cause) {
      error = errorText(cause)
    }
  }

  async function copyPath(path: string) {
    await copyText(path, t('copied'))
  }

  async function copyError(message: string) {
    await copyText(message, t('errorCopied'))
  }

  async function saveProfile() {
    if (blocked || savingProfile) return
    if (!profile || !profileName.trim()) {
      error = t('invalidProfileName')
      return
    }
    if (!capabilities || !supportedProfile(profile, capabilities)) {
      error = t('invalidProfile')
      return
    }
    savingProfile = true
    error = ''
    notice = ''
    const hasVideoEnc = !!profile.video_encoder && profile.video_encoder !== 'copy'
    const hasAudioEnc = !!profile.audio_encoder && profile.audio_encoder !== 'copy'
    const videoOptions = hasVideoEnc ? parseEncoderOptions(videoOptionsText) : {}
    const audioOptions = hasAudioEnc ? parseEncoderOptions(audioOptionsText) : {}
    if (!videoOptions || !audioOptions) {
      openOptions = true
      error = t('invalidEncoderOptions')
      savingProfile = false
      return
    }
    const custom: Profile = {
      ...profile,
      id: generateProfileId(),
      name: profileName.trim(),
      video_options: videoOptions,
      audio_options: audioOptions,
    }
    try {
      await api.saveProfile(custom)
      profiles = [...profiles, custom]
      draftProfile = null
      profileID = custom.id
      profileName = ''
      notice = t('profileSaved')
      onToast?.('success', t('profileSaved'))
    } catch (cause) {
      error = errorText(cause)
    } finally {
      savingProfile = false
    }
  }

  async function deleteSelectedProfile() {
    if (!isCustomDeletable || deletingProfile || blocked) return
    const targetId = profileID
    deletingProfile = true
    error = ''
    notice = ''
    try {
      await api.deleteProfile(targetId)
      profiles = profiles.filter(item => item.id !== targetId)
      if (profiles.length > 0) chooseProfile(profiles[0].id)
      else if (capabilities) {
        const fallback = seedFallbackProfile(capabilities)
        if (fallback) chooseProfile('', fallback)
        else { profileID = ''; draftProfile = null }
      }
      notice = t('profileDeleted')
      onToast?.('info', t('profileDeleted'))
    } catch (cause) {
      error = errorText(cause)
    } finally {
      deletingProfile = false
    }
  }

  function jobEncoderBadge(job: Job): string {
    const v = job.spec.profile.video_encoder
    const a = job.spec.profile.audio_encoder
    if (v === 'copy' || (!v && a === 'copy')) return t('streamCopyBadge')
    if (v && isHardwareEncoder(v, capabilities)) return t('hardwareBadge')
    if (v || a) return t('softwareBadge')
    return ''
  }
</script>

<section class="screen queue-screen" aria-labelledby="queue-title">
  <header class="screen-heading">
    <div>
      <h1 id="queue-title">{t('queueTitle')}</h1>
      <p>{t('queueIntro')}</p>
    </div>
    {#if !showEmpty}
      <div class="button-row">
        <button class="strong" disabled={blocked || picking || enqueueing} on:click={openFiles}>{t('addFiles')}</button>
        <button type="button" aria-expanded={pathEditor} on:click={() => pathEditor = !pathEditor} disabled={blocked || enqueueing}>{t('pathsButton')}</button>
      </div>
    {/if}
  </header>

  {#if activeCount > 0 && sleepStatusError && !sleepWarningDismissed}
    <div class="inline-banner inline-banner-warning" role="status" transition:fade={{ duration: reducedMotion ? 0 : 140 }}>
      <span>{t('sleepUnavailable')} {sleepStatusError}</span>
      <button type="button" class="compact-btn" on:click={() => sleepWarningDismissed = true}>{t('dismiss')}</button>
    </div>
  {/if}

  {#if pathEditor}
    <form class="path-editor" transition:fade={{ duration: reducedMotion ? 0 : 140 }} on:submit|preventDefault={() => addPaths(pathText.split(/\r?\n/))}>
      <label for="file-paths">{t('pathsLabel')}</label>
      <textarea id="file-paths" class="mono-input" rows="4" bind:value={pathText} required aria-describedby="paths-help"></textarea>
      <p class="hint" id="paths-help">{t('pathsHelp')}</p>
      {#if error}<p role="alert" class="message message-error error-detail">{error}</p>{/if}
      <div class="button-row">
        <button class="strong" type="submit" disabled={enqueueing}>{t('probeFiles')}</button>
        <button type="button" on:click={() => pathEditor = false}>{t('close')}</button>
      </div>
    </form>
  {/if}

  {#if loading}
    <p class="state-panel" role="status">{t('loadingQueue')}</p>
  {/if}

  {#if loadError}
    <div class="state-panel state-panel-error" role="alert">
      <h2>{t('queueLoadError')}</h2>
      <p class="error-detail">{loadError}</p>
      <button on:click={loadQueue}>{t('retryLoad')}</button>
    </div>
  {/if}

  {#if showEmpty}
    <div class="empty-state">
      <div class="empty-icon" aria-hidden="true">
        <svg viewBox="0 0 40 40" width="32" height="32" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
          <rect x="5" y="7" width="30" height="22" rx="3" />
          <path d="M11 7v22M29 7v22M5 13h6M5 23h6M29 13h6M29 23h6" />
          <path d="M20 22v-9M16.5 16.5L20 13l3.5 3.5" />
          <path d="M13 33h14" />
        </svg>
      </div>
      <h2>{t('emptyTitle')}</h2>
      <p>{t('emptyHelp')}</p>
      <p class="empty-drop-hint">{t('emptyDropHint')}</p>
      <div class="empty-capabilities" aria-label={t('emptyFormatsLabel')}>
        <div class="format-pills">
          {#each EMPTY_FORMAT_PILLS as fmt}
            <span class="pill pill-format">{fmt}</span>
          {/each}
        </div>
        {#if detectedHwBackends.length > 0}
          <p class="empty-hw-line">
            <span class="pill pill-success">
              <span class="status-dot" aria-hidden="true"></span>
              {t('emptyHwReady', { backends: detectedHwBackends.join(', ') })}
            </span>
          </p>
        {/if}
      </div>
      <div class="button-row empty-actions">
        <button class="strong" on:click={openFiles} disabled={blocked || picking || enqueueing}>{t('addFiles')}</button>
        <button type="button" aria-expanded={pathEditor} on:click={() => pathEditor = !pathEditor} disabled={blocked || enqueueing}>{t('pathsButton')}</button>
      </div>
    </div>
  {/if}

  {#if error && !sources.length && !pathEditor}
    <p role="alert" class="message message-error error-detail">{error}</p>
  {/if}
  {#if notice && !sources.length}
    <p role="status" class="message message-success">{notice}</p>
  {/if}

  {#if sources.length > 0 || jobs.length > 0}
    <div class:queue-workspace={sources.length > 0}>
      {#if sources.length}
        <section class="source-section" aria-labelledby="sources-title">
          <div class="section-heading">
            <div>
              <div class="section-title-group">
                <h2 id="sources-title">{t('sources')} <span class="count">{sources.length}</span></h2>
                {#if readySources.length > 0}
                  <span class="pill pill-muted batch-meta-pill">
                    {t('batchSummary', {
                      count: readySources.length,
                      size: formatBytes(totalSourcesSize),
                      duration: totalSourcesDuration > 0 ? formatTime(totalSourcesDuration) : t('unknown'),
                    })}
                  </span>
                {/if}
              </div>
              <p class="hint">{t('sourceHelp')}</p>
            </div>
            <div class="button-row">
              {#if hasSelectOutputDir}
                <button type="button" class="compact-btn" disabled={enqueueing} on:click={chooseBatchOutputDirectory}>{t('batchOutputDir')}</button>
              {/if}
              <button type="button" class="compact-btn danger-action" disabled={enqueueing} on:click={clearAllSources}>{t('clearSources')}</button>
            </div>
          </div>

          {#if allAudioOnly && profile?.video_encoder}
            <div class="inline-banner inline-banner-info audio-only-banner" role="status">
              <span>{t('audioOnlyHint')}</span>
              {#if quickAudioProfiles.length > 0}
                <div class="quick-preset-actions" aria-label={t('quickAudioPresets')}>
                  {#each quickAudioProfiles as audioProfile (audioProfile.id)}
                    <button
                      type="button"
                      class="compact-btn chip-btn"
                      disabled={enqueueing}
                      on:click={() => chooseProfile(audioProfile.id)}
                    >
                      {displayProfileName(audioProfile)}
                    </button>
                  {/each}
                </div>
              {/if}
            </div>
          {/if}

          <ol class="source-list">
            {#each sources as source, index (source.path)}
              {@const isIncompatible = incompatiblePaths.has(source.path)}
              {@const isAudioSource = isAudioOnlySource(source)}
              {@const containerBadge = source.info ? formatContainerLabel(source.info.container, source.path) : ''}
              {@const resolution = sourceResolution(source)}
              <li class="source-row" animate:flip={{ duration: reducedMotion ? 0 : 180 }}>
                <div class="source-heading">
                  <div class="source-title-group">
                    <span class="media-icon" class:media-icon-audio={isAudioSource} class:media-icon-video={!isAudioSource} aria-hidden="true">
                      {#if isAudioSource}
                        <svg viewBox="0 0 20 20" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                          <path d="M4 10v0M7 7v6M10 4v12M13 7v6M16 10v0" />
                        </svg>
                      {:else}
                        <svg viewBox="0 0 20 20" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
                          <rect x="2.5" y="4" width="15" height="12" rx="2" />
                          <path d="M6 4v12M14 4v12M2.5 8H6M2.5 12H6M14 8h3.5M14 12h3.5" />
                        </svg>
                      {/if}
                    </span>
                    <strong title={source.path}>{fileName(source.path)}</strong>
                    {#if containerBadge}
                      <span class="pill pill-format">{containerBadge}</span>
                    {/if}
                    {#if mode === 'concatenate' && source.state === 'ready' && sources.length > 1}
                      <span class="pill" class:pill-danger={isIncompatible} class:pill-success={!isIncompatible}>
                        {isIncompatible ? t('concatIncompatibleBadge') : t('concatCompatible')}
                      </span>
                    {/if}
                  </div>
                  <div class="row-actions">
                    <button disabled={index === 0 || enqueueing} on:click={() => moveSource(index, -1)} aria-label={`${t('up')}: ${fileName(source.path)}`}>{t('up')}</button>
                    <button disabled={index === sources.length - 1 || enqueueing} on:click={() => moveSource(index, 1)} aria-label={`${t('down')}: ${fileName(source.path)}`}>{t('down')}</button>
                    <button class="danger-action" disabled={enqueueing} aria-label={t('removeSource', { name: fileName(source.path) })} on:click={() => removeSource(source.path)}>{t('remove')}</button>
                  </div>
                </div>
                <p class="file-path" title={source.path}>{middleTruncate(parentDirectory(source.path) || source.path)}</p>
                {#if source.state === 'probing'}
                  <div class="probe-status" role="status">
                    <div class="progress-track indeterminate progress-slim" aria-hidden="true"><div class="progress-fill"></div></div>
                    <span>{t('probing')}</span>
                  </div>
                {:else if source.state === 'error'}
                  <div class="row-alert" role="alert">
                    <p>{t('probeError')}</p>
                    <p class="error-detail">{source.error}</p>
                    <button on:click={() => inspect(source.path)} disabled={enqueueing}>{t('retry')}</button>
                  </div>
                {:else if source.info}
                  <div class="media-meta-chips">
                    {#if resolution}
                      <span class="meta-chip">{resolution}</span>
                    {/if}
                    <span class="meta-chip">{t('duration')}: {source.info.durationSeconds > 0 ? formatTime(source.info.durationSeconds) : t('unknown')}</span>
                    <span class="meta-chip">{t('size')}: {formatBytes(source.info.sizeBytes)}</span>
                  </div>
                  <ul class="stream-summary">
                    {#each source.info.streams as stream}
                      <li class={`stream-badge stream-badge-${stream.type}`}>
                        <span class="stream-kind">{stream.type === 'video' ? t('video') : stream.type === 'audio' ? t('audio') : stream.type === 'subtitle' ? t('subtitle') : t('dataStream')}</span>
                        <span>{streamLabel(stream)}</span>
                      </li>
                    {/each}
                  </ul>
                  {#if mode === 'individual'}
                    <div class="field source-output-field">
                      <label for={`source-output-${index}`}>{t('output')}</label>
                      <div class="inline-controls">
                        <input id={`source-output-${index}`} class="mono-input" bind:value={source.output} disabled={enqueueing} spellcheck="false" placeholder={t('outputPending')} />
                        {#if hasSelectOutputFile}
                          <button type="button" class="compact-btn" disabled={enqueueing} on:click={() => browseSourceOutput(source)}>{t('browseOutput')}</button>
                        {/if}
                      </div>
                    </div>
                  {/if}
                {/if}
              </li>
            {/each}
          </ol>
        </section>
      {/if}

      {#if sources.length}
        <aside class="queue-inspector">
          <section class="conversion-section" aria-labelledby="conversion-title">
            <div class="conversion-header">
              <h2 id="conversion-title">{t('conversion')}</h2>
              <button type="button" class="compact-btn" on:click={loadProfiles} disabled={profilesLoading || enqueueing}>{t('refreshCapabilities')}</button>
            </div>
            <div class="conversion-body">
              {#if profilesLoading || profileError || (!profilesLoading && capabilities && !profiles.length)}
                <div class="conversion-notices">
                  {#if profilesLoading}<p role="status" class="hint">{t('loadingProfiles')}</p>{/if}
                  {#if profileError}
                    <div class="row-alert" role="alert">
                      <p class="error-detail">{profileError}</p>
                      <button type="button" on:click={loadProfiles}>{t('retry')}</button>
                    </div>
                  {/if}
                  {#if !profilesLoading && capabilities && !profiles.length}<p role="status" class="hint">{t('noProfiles')}</p>{/if}
                </div>
              {/if}

              <fieldset disabled={enqueueing || savingProfile || profilesLoading || !capabilities} class="conversion-fieldset">
                <div class="field-grid">
                  <label>{t('mode')}
                    <select bind:value={mode}>
                      <option value="individual">{t('individual')}</option>
                      <option value="concatenate">{t('concatenate')}</option>
                    </select>
                  </label>

                  <div class="field">
                    <label for="profile-select">{t('profile')}</label>
                    <div class="inline-controls">
                      <select id="profile-select" value={profileID} on:change={event => chooseProfile(event.currentTarget.value)}>
                        {#if draftProfile}<option value="">{t('customSetup')}</option>{/if}
                        {#each profiles as item}<option value={item.id}>{displayProfileName(item)}</option>{/each}
                      </select>
                      {#if isCustomDeletable}
                        <button type="button" class="compact-btn danger-action" disabled={deletingProfile || blocked} on:click={deleteSelectedProfile}>{t('deleteProfile')}</button>
                      {/if}
                    </div>
                  </div>

                  {#if mode === 'concatenate'}
                    <div class="field full-width">
                      <label for="concat-output">{t('output')}</label>
                      <div class="inline-controls">
                        <input id="concat-output" class="mono-input" bind:value={concatOutput} spellcheck="false" required placeholder={t('outputPending')} />
                        {#if hasSelectOutputFile}
                          <button type="button" class="compact-btn" disabled={enqueueing} on:click={browseConcatOutput}>{t('browseOutput')}</button>
                        {/if}
                      </div>
                      <p class="hint">{t('concatHelp')}</p>
                    </div>
                  {/if}

                  <label>{t('container')}
                    <select value={profile?.container} on:change={event => chooseCapability('container', event.currentTarget.value)}>
                      {#if profile && !containers.includes(profile.container)}<option value={profile.container} disabled>{profile.container} ({t('unavailable')})</option>{/if}
                      {#each containers as value}<option value={value}>{value}</option>{/each}
                    </select>
                  </label>

                  <div class="field">
                    <label for="hardware-decode">{t('hardwareDecode')}</label>
                    <select id="hardware-decode" bind:value={hardwareDecode}>
                      <option value="auto">{t('decodeAuto')}</option>
                      <option value="off">{t('decodeOff')}</option>
                      {#if hardwareDecode.startsWith('backend:') && !decoderBackends.includes(hardwareDecode.slice(8))}
                        <option value={hardwareDecode} disabled>{hardwareDecode.slice(8)} ({t('unavailable')})</option>
                      {/if}
                      {#each decoderBackends as backend}<option value={`backend:${backend}`}>{formatBackendName(backend)}</option>{/each}
                    </select>
                    {#if capabilities}
                      <p class="hint hw-pill-line">
                        <span class="pill" class:pill-success={decoderBackends.length > 0} class:pill-muted={decoderBackends.length === 0}>
                          {decoderBackends.length > 0
                            ? t('hwDetected', { backends: decoderBackends.map(formatBackendName).join(', ') })
                            : t('hwNoneDetected')}
                        </span>
                      </p>
                    {/if}
                  </div>

                  <div class="field full-width">
                    <div class="field-label-row">
                      <label for="video-encoder">{t('videoEncoder')}</label>
                      {#if videoCounterpart}
                        <button type="button" class="counterpart-btn" on:click={switchVideoCounterpart}>
                          {videoCounterpart.hardware
                            ? t('switchToHardware', { encoder: videoCounterpart.name })
                            : t('switchToSoftware', { encoder: videoCounterpart.name })}
                        </button>
                      {/if}
                    </div>
                    <select id="video-encoder" value={profile?.video_encoder} on:change={event => chooseCapability('video_encoder', event.currentTarget.value)}>
                      {#if profile && !videoEncoderNames.includes(profile.video_encoder)}<option value={profile.video_encoder} disabled>{profile.video_encoder} ({t('unavailable')})</option>{/if}
                      <option value="">{t('noVideo')}</option>
                      <option value="copy" disabled={mode === 'concatenate'}>{t('streamCopy')}</option>
                      {#if hwVideoEncoders.length}
                        <optgroup label={t('hardwareGroup')}>
                          {#each hwVideoEncoders as encoder}<option value={encoder.name}>{formatEncoderLabel(encoder)}</option>{/each}
                        </optgroup>
                      {/if}
                      {#if swVideoEncoders.length}
                        <optgroup label={t('softwareGroup')}>
                          {#each swVideoEncoders as encoder}<option value={encoder.name}>{formatEncoderLabel(encoder)}</option>{/each}
                        </optgroup>
                      {/if}
                    </select>
                    {#if activeQualitySpec}
                      <div class="quick-control-row">
                        <span class="quick-control-label">
                          {t('qualityPreset')}
                          <span class="quick-param-key">{activeQualitySpec.key}</span>
                        </span>
                        <div class="chip-group" role="group" aria-label={t('qualityPreset')}>
                          {#each QUALITY_TIERS as tier (tier)}
                            <button
                              type="button"
                              class="chip-btn"
                              class:active={activeQualityTier === tier}
                              aria-pressed={activeQualityTier === tier}
                              title={`${activeQualitySpec.key}=${activeQualitySpec.values[tier]}`}
                              on:click={() => selectQualityTier(tier)}
                            >
                              {qualityTierLabel(tier)}
                            </button>
                          {/each}
                        </div>
                      </div>
                    {/if}
                  </div>

                  <div class="field full-width">
                    <label for="audio-encoder">{t('audioEncoder')}</label>
                    <select id="audio-encoder" value={profile?.audio_encoder} on:change={event => chooseCapability('audio_encoder', event.currentTarget.value)}>
                      {#if profile && !audioEncoderNames.includes(profile.audio_encoder)}<option value={profile.audio_encoder} disabled>{profile.audio_encoder} ({t('unavailable')})</option>{/if}
                      <option value="">{t('noAudio')}</option>
                      <option value="copy" disabled={mode === 'concatenate'}>{t('streamCopy')}</option>
                      {#if hwAudioEncoders.length}
                        <optgroup label={t('hardwareGroup')}>
                          {#each hwAudioEncoders as encoder}<option value={encoder.name}>{formatEncoderLabel(encoder)}</option>{/each}
                        </optgroup>
                      {/if}
                      {#if swAudioEncoders.length}
                        <optgroup label={t('softwareGroup')}>
                          {#each swAudioEncoders as encoder}<option value={encoder.name}>{formatEncoderLabel(encoder)}</option>{/each}
                        </optgroup>
                      {/if}
                    </select>
                    {#if showAudioBitrateChips}
                      <div class="quick-control-row">
                        <span class="quick-control-label">{t('audioBitrate')}</span>
                        <div class="chip-group" role="group" aria-label={t('audioBitrate')}>
                          {#each AUDIO_BITRATE_PRESETS as bitrate (bitrate)}
                            <button
                              type="button"
                              class="chip-btn"
                              class:active={activeAudioBitrate === bitrate}
                              aria-pressed={activeAudioBitrate === bitrate}
                              on:click={() => selectAudioBitrate(bitrate)}
                            >
                              {bitrate}
                            </button>
                          {/each}
                        </div>
                      </div>
                    {/if}
                  </div>
                </div>

                <details class="advanced-section" bind:open={openStreams}>
                  <summary>
                    <span class="summary-label">{t('streams')}</span>
                    {#if activeStreamsCount > 0}<span class="pill pill-accent">{t('activeFilters', { count: activeStreamsCount })}</span>{/if}
                  </summary>
                  <div class="advanced-body">
                    <p class="hint">{t('streamHelp')}</p>
                    {#if mode === 'concatenate' && capabilities && !capabilities.concatSubtitles}
                      <p class="hint">{t('concatSubtitleHelp')}</p>
                    {/if}
                    <div class="field-grid">
                      {#if profile?.video_encoder}
                        <label>{t('videoStream')}
                          <select bind:value={videoStream}>
                            <option value={null}>{t('automatic')}</option>
                            {#each streamList.filter(stream => stream.type === 'video') as stream}<option value={stream.index}>{streamLabel(stream)}</option>{/each}
                          </select>
                        </label>
                      {/if}
                      {#if profile?.video_encoder}
                        <label>{t('subtitleStream')}
                          <select bind:value={subtitleStream} on:change={() => { if (subtitleStream === null) subtitleMode = 'none' }}>
                            <option value={null}>{t('none')}</option>
                            {#each streamList.filter(stream => stream.type === 'subtitle') as stream}<option value={stream.index}>{streamLabel(stream)}</option>{/each}
                          </select>
                        </label>
                        <label>{t('subtitle')}
                          <select bind:value={subtitleMode} disabled={subtitleStream === null}>
                            <option value="none">{t('none')}</option>
                            <option value="copy" disabled={!subtitleCopyAllowed}>{t('copy')}</option>
                            <option value="burn" disabled={!subtitleBurnAllowed}>{t('burn')}</option>
                          </select>
                        </label>
                      {/if}
                      {#if profile?.audio_encoder}
                        <fieldset class="audio-streams full-width">
                          <legend>{t('audioStreams')}</legend>
                          <div class="audio-streams-list">
                            {#each streamList.filter(stream => stream.type === 'audio') as stream}
                              <label class="check-field check-field-compact"><input type="checkbox" bind:group={audioStreams} value={stream.index} /><span>{streamLabel(stream)}</span></label>
                            {/each}
                          </div>
                        </fieldset>
                      {/if}
                    </div>
                  </div>
                </details>

                <div class="advanced-section-wrap">
                  <details class="advanced-section" bind:open={openFilters}>
                    <summary class:has-inline-action={activeFiltersCount > 0}>
                      <span class="summary-label">{t('filters')}</span>
                      {#if activeFiltersCount > 0}<span class="pill pill-accent">{t('activeFilters', { count: activeFiltersCount })}</span>{/if}
                    </summary>
                    <div class="advanced-body">
                      <div class="field-grid">
                        <label>{t('start')}<input type="number" min="0" step="any" bind:value={trimStart} on:wheel={preventWheelNumber} /></label>
                        <label>{t('end')}<input type="number" min="0" step="any" bind:value={trimEnd} on:wheel={preventWheelNumber} /></label>
                      </div>
                      {#if profile?.video_encoder && !videoCopySelected}
                        <h3 class="subsection-title">{t('crop')}</h3>
                        <label class="check-field crop-toggle"><input type="checkbox" bind:checked={cropEnabled} /><span>{t('cropEnabled')}</span></label>
                        {#if cropEnabled}
                          <div class="field-grid four-columns">
                            <label>{t('x')}<input type="number" min="0" step="1" bind:value={crop.x} on:wheel={preventWheelNumber} /></label>
                            <label>{t('y')}<input type="number" min="0" step="1" bind:value={crop.y} on:wheel={preventWheelNumber} /></label>
                            <label>{t('width')}<input type="number" min="2" step="2" bind:value={crop.width} on:wheel={preventWheelNumber} /></label>
                            <label>{t('height')}<input type="number" min="2" step="2" bind:value={crop.height} on:wheel={preventWheelNumber} /></label>
                          </div>
                        {/if}
                        <h3 class="subsection-title">{t('scale')}</h3>
                        <p class="hint scale-hint">{t('scaleHelp')}</p>
                        <div class="quick-control-row resolution-preset-row">
                          <span class="quick-control-label">{t('resolutionPreset')}</span>
                          <div class="chip-group" role="group" aria-label={t('resolutionPreset')}>
                            {#each RESOLUTION_PRESETS as preset (preset.id)}
                              <button
                                type="button"
                                class="chip-btn"
                                class:active={activeResolutionPreset === preset.id}
                                aria-pressed={activeResolutionPreset === preset.id}
                                on:click={() => selectResolutionPreset(preset.width, preset.height)}
                              >
                                {preset.id === 'original' ? t('resolutionOriginal') : preset.id}
                              </button>
                            {/each}
                          </div>
                        </div>
                        <div class="field-grid">
                          <label>{t('width')}<input type="number" min="-2" step="2" bind:value={width} on:wheel={preventWheelNumber} /></label>
                          <label>{t('height')}<input type="number" min="-2" step="2" bind:value={height} on:wheel={preventWheelNumber} /></label>
                          <label>{t('fps')}<input bind:value={frameRate} placeholder="24000/1001" /></label>
                          <label class="check-field field-align-end"><input type="checkbox" bind:checked={deinterlace} /><span>{t('deinterlace')}</span></label>
                        </div>
                      {:else if videoCopySelected}
                        <p class="hint">{t('copyIncompatibleFilters')}</p>
                      {/if}
                    </div>
                  </details>
                  {#if activeFiltersCount > 0}
                    <button type="button" class="compact-btn advanced-inline-reset" on:click={resetFilters}>{t('resetFilters')}</button>
                  {/if}
                </div>

                <details class="advanced-section" bind:open={openOptions}>
                  <summary>
                    <span class="summary-label">{t('encoderOptions')}</span>
                    {#if activeOptionsCount > 0}<span class="pill pill-accent">{t('activeFilters', { count: activeOptionsCount })}</span>{/if}
                  </summary>
                  <div class="advanced-body">
                    <p class="hint">{t('encoderOptionsHelp')}</p>
                    <div class="field-grid">
                      <label>{t('videoOptions')}<textarea class="mono-input" rows="3" bind:value={videoOptionsText} spellcheck="false" disabled={!profile?.video_encoder || videoCopySelected}></textarea></label>
                      <label>{t('audioOptions')}<textarea class="mono-input" rows="3" bind:value={audioOptionsText} spellcheck="false" disabled={!profile?.audio_encoder || profile?.audio_encoder === 'copy'}></textarea></label>
                    </div>
                  </div>
                </details>

                <div class="profile-save">
                  <label for="profile-name">{t('profileName')}</label>
                  <div class="inline-controls">
                    <input id="profile-name" bind:value={profileName} />
                    <button type="button" disabled={blocked || savingProfile || !supportedSetup} on:click={saveProfile}>{savingProfile ? t('saving') : t('saveProfile')}</button>
                  </div>
                </div>
              </fieldset>
            </div>

            <div class="conversion-footer">
              {#if error && !pathEditor}
                <p role="alert" class="message message-error error-detail">{error}</p>
              {/if}
              {#if notice}
                <p role="status" class="message message-success">{notice}</p>
              {/if}
              <p class="hint">{t('outputHelp')}</p>
              <div class="form-footer">
                <button type="button" disabled={blocked || profilesLoading || !ready || !supportedSetup || enqueueing || savingProfile} on:click={() => enqueue(false)}>
                  {enqueueing ? t('enqueueing') : t('queueJobs')}
                </button>
                <button type="button" class="strong" disabled={blocked || profilesLoading || !ready || !supportedSetup || enqueueing || savingProfile} on:click={() => enqueue(true)}>
                  {enqueueing ? t('enqueueing') : t('addAndStart')}
                </button>
              </div>
            </div>
          </section>
        </aside>
      {/if}

      {#if jobs.length}
        <section class="jobs-section" class:jobs-section-solo={!sources.length} aria-labelledby="jobs-title">
          <div class="section-heading">
            <div class="section-title-group">
              <h2 id="jobs-title">{t('queuedJobs')} <span class="count">{jobs.length}</span></h2>
              {#if queueStatus.paused}
                <span class="status-pill status-paused">
                  <span class="status-dot" aria-hidden="true"></span>
                  {t('queuePaused')}
                </span>
              {:else if activeCount > 0 || (queueStatus.started && queuedCount > 0)}
                <span class="status-pill status-running">
                  <span class="status-dot" aria-hidden="true"></span>
                  {t('queueRunning')}
                </span>
              {/if}
            </div>
            <div class="button-row">
              {#if hasRetryFailed && failedCount > 0}
                <button type="button" class="compact-btn" disabled={blocked || retryingFailed || retryingSingleJobs.size > 0} on:click={retryAllFailed}>
                  {retryingFailed ? t('retryingFailed') : t('retryFailed')}
                </button>
              {/if}
              {#if hasCancelAll && activeCount > 0}
                <button type="button" class="compact-btn danger-action" disabled={blocked || cancellingAll} on:click={cancelAll}>{t('cancelAll')}</button>
              {/if}
              {#if hasClearFinished && finishedCount > 0}
                <button type="button" class="compact-btn" disabled={clearingFinished} on:click={clearFinished}>{t('clearFinished')}</button>
              {/if}
              {#if hasPauseQueue && queueStatus.started && !queueStatus.paused && (activeCount > 0 || queuedCount > 0)}
                <button type="button" disabled={blocked || pausing || loading} on:click={pauseQueue}>
                  {t('pauseQueue')}
                </button>
              {:else if queueStatus.paused && queuedCount > 0}
                <button type="button" class="strong" disabled={blocked || starting || loading} on:click={startQueue}>
                  {starting ? t('starting') : t('resumeQueue')}
                </button>
              {:else}
                <button
                  type="button"
                  class="strong"
                  disabled={blocked || starting || loading || queuedCount === 0}
                  on:click={startQueue}
                >
                  {starting ? t('starting') : t('startQueue')}
                </button>
              {/if}
            </div>
          </div>

          {#if jobs.length > 1}
            <div class="jobs-toolbar">
              <div class="job-filter-bar" role="group" aria-label={t('queuedJobs')}>
                <button type="button" class="filter-chip" class:active={jobFilter === 'all'} aria-pressed={jobFilter === 'all'} on:click={() => jobFilter = 'all'}>
                  {t('filterAll')} <span class="filter-count">{jobs.length}</span>
                </button>
                <button type="button" class="filter-chip" class:active={jobFilter === 'active'} aria-pressed={jobFilter === 'active'} on:click={() => jobFilter = 'active'}>
                  {t('filterActive')} <span class="filter-count">{activeCount}</span>
                </button>
                <button type="button" class="filter-chip" class:active={jobFilter === 'queued'} aria-pressed={jobFilter === 'queued'} on:click={() => jobFilter = 'queued'}>
                  {t('filterQueued')} <span class="filter-count">{queuedCount}</span>
                </button>
                <button type="button" class="filter-chip" class:active={jobFilter === 'completed'} aria-pressed={jobFilter === 'completed'} on:click={() => jobFilter = 'completed'}>
                  {t('filterCompleted')} <span class="filter-count">{completedCount}</span>
                </button>
                <button type="button" class="filter-chip" class:active={jobFilter === 'failed'} aria-pressed={jobFilter === 'failed'} on:click={() => jobFilter = 'failed'}>
                  {t('filterFailed')} <span class="filter-count">{failedCount}</span>
                </button>
              </div>
              {#if batchProgress}
                <div class="batch-progress-summary">
                  <div class="batch-progress-head">
                    <span>{t('completed')} {batchProgress.completed}/{batchProgress.total}</span>
                    <span class="progress-pct">{batchProgress.percent.toFixed(0)}%</span>
                  </div>
                  <div class="progress-track progress-batch" class:completed={batchProgress.completed === batchProgress.total} aria-hidden="true">
                    <div class="progress-fill" style={`--progress: ${batchProgress.percent / 100}`}></div>
                  </div>
                </div>
              {/if}
            </div>
          {/if}

          {#if filteredJobs.length === 0}
            <p class="empty-filter-state" role="status">{t('noMatchingJobs')}</p>
          {:else}
            <ol class="job-list">
              {#each filteredJobs as job (job.id)}
                {@const isIndeterminate = job.state === 'probing' || (job.state === 'running' && !(job.progress?.totalDuration > 0))}
                {@const percent = job.state === 'completed' ? 100 : progressPercent(job.progress?.outTime || 0, job.progress?.totalDuration || 0)}
                {@const roundedPercent = Math.round(percent * 10) / 10}
                {@const isBusy = busyJobs.has(job.id)}
                {@const isCancelling = cancellingJobs.has(job.id)}
                {@const badge = jobEncoderBadge(job)}
                {@const isAudioJob = isAudioOnlyJob(job)}
                {@const compression = job.state === 'completed' ? formatCompressionDelta(job.inputSizeBytes, job.outputSizeBytes) : null}
                {@const elapsed = job.state === 'completed' ? formatElapsedMs(job.elapsedMs) : ''}
                <li class={`job-row job-state-${job.state}`} class:encoding={job.state === 'running'}>
                  <div class="job-heading">
                    <div class="job-name">
                      <div class="job-title-line">
                        <span class="media-icon" class:media-icon-audio={isAudioJob} class:media-icon-video={!isAudioJob} aria-hidden="true">
                          {#if isAudioJob}
                            <svg viewBox="0 0 20 20" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">
                              <path d="M4 10v0M7 7v6M10 4v12M13 7v6M16 10v0" />
                            </svg>
                          {:else}
                            <svg viewBox="0 0 20 20" width="16" height="16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">
                              <rect x="2.5" y="4" width="15" height="12" rx="2" />
                              <path d="M6 4v12M14 4v12M2.5 8H6M2.5 12H6M14 8h3.5M14 12h3.5" />
                            </svg>
                          {/if}
                        </span>
                        <strong title={job.spec.outputPath}>{fileName(job.spec.outputPath)}</strong>
                        <span class={`status-pill status-${job.state}`}>
                          <span class="status-dot" aria-hidden="true"></span>
                          {job.state === 'probing' ? t('probingBadge') : t(job.state)}
                        </span>
                        {#if badge}
                          <span class="pill pill-muted">{badge}</span>
                        {/if}
                      </div>
                      <p class="file-path" title={job.spec.outputPath}>{middleTruncate(parentDirectory(job.spec.outputPath) || job.spec.outputPath)}</p>
                      <p class="hint job-meta">{displayProfileName(job.spec.profile)} · {t('fileCount', { count: job.spec.inputs.length })}</p>
                    </div>
                    <div class="row-actions">
                      {#if job.state === 'running' || job.state === 'probing'}
                        <button class="danger-action" disabled={isBusy || isCancelling} on:click={() => jobAction(job, 'cancel')}>
                          {isCancelling ? t('cancelling') : t('cancel')}
                        </button>
                      {:else}
                        {#if job.state === 'completed'}
                          {#if hasRevealInFolder}
                            <button type="button" on:click={() => revealOutput(job.spec.outputPath)}>{t('revealFile')}</button>
                          {/if}
                          <button type="button" on:click={() => copyPath(job.spec.outputPath)}>{t('copyPath')}</button>
                        {/if}
                        {#if (job.state === 'failed' || job.state === 'cancelled') && hasRetryJob}
                          <button type="button" disabled={blocked || isBusy || retryingFailed} on:click={() => jobAction(job, 'retry')}>{t('retry')}</button>
                        {/if}
                        <button class="danger-action" disabled={blocked || isBusy} on:click={() => jobAction(job, 'remove')}>{t('remove')}</button>
                      {/if}
                    </div>
                  </div>

                  {#if job.state === 'probing' || job.state === 'running' || job.state === 'completed'}
                    <div class="progress-line">
                      <div
                        class="progress-track"
                        class:indeterminate={isIndeterminate}
                        class:completed={job.state === 'completed'}
                        role="progressbar"
                        aria-valuemin={0}
                        aria-valuemax={100}
                        aria-valuenow={isIndeterminate ? undefined : roundedPercent}
                        aria-label={`${fileName(job.spec.outputPath)}: ${job.state === 'probing' ? t('probingBadge') : t(job.state)}`}
                      >
                        <div class="progress-fill" style={`--progress: ${isIndeterminate ? 0.35 : percent / 100}`}></div>
                      </div>
                      {#if !isIndeterminate}
                        <span class="progress-pct">{percent.toFixed(1)}%</span>
                      {/if}
                    </div>
                  {/if}

                  {#if job.state === 'running'}
                    <div class="progress-details">
                      <span>{t('encoded')}: {formatTime((job.progress?.outTime || 0) / 1e9)}</span>
                      {#if job.progress?.speed > 0}
                        <span>{t('speed')}: {job.progress.speed.toFixed(2)}×</span>
                        {#if job.progress.totalDuration > 0}
                          <span>{t('remaining')}: {formatTime(Math.max(0, (job.progress.totalDuration - job.progress.outTime) / 1e9 / job.progress.speed))}</span>
                        {/if}
                      {/if}
                    </div>
                  {/if}
                  {#if job.state === 'completed'}
                    {#if compression || elapsed}
                      <div class="job-completion-stats">
                        {#if compression}
                          <span class="compression-stat" title={t('sizeSavings')}>
                            <span>{compression.input} → {compression.output}</span>
                            <span class="pill" class:pill-success={compression.deltaPercent <= 0} class:pill-warning={compression.deltaPercent > 0}>
                              {compression.deltaPercent > 0 ? `+${compression.deltaPercent}%` : `${compression.deltaPercent}%`}
                            </span>
                          </span>
                        {/if}
                        {#if compression && elapsed}
                          <span class="meta-sep" aria-hidden="true">·</span>
                        {/if}
                        {#if elapsed}
                          <span class="elapsed-stat">{t('elapsedTime')} {elapsed}</span>
                        {/if}
                      </div>
                    {:else}
                      <p class="job-note">{t('completedHelp')}</p>
                    {/if}
                  {/if}
                  {#if job.state === 'failed'}
                    <div class="row-alert" role="alert">
                      <div class="row-alert-head">
                        <p class="error-detail">{job.error}</p>
                        {#if job.error}
                          <button type="button" class="compact-btn" on:click={() => copyError(job.error)}>{t('copyError')}</button>
                        {/if}
                      </div>
                      <p>{t('failedHelp')}</p>
                    </div>
                  {/if}
                  {#if job.state === 'cancelled'}
                    <p class="job-note">{t('cancelledHelp')}</p>
                  {/if}
                </li>
              {/each}
            </ol>
          {/if}
        </section>
      {/if}
    </div>
  {/if}
</section>

{#if overwritePrompt}
  <div class="modal-backdrop" transition:fade={{ duration: reducedMotion ? 0 : 120 }}>
    <button type="button" class="modal-scrim" tabindex="-1" aria-hidden="true" on:click={() => resolveOverwrite('cancel')}></button>
    <div
      class="modal-dialog"
      role="dialog"
      aria-modal="true"
      aria-labelledby="overwrite-title"
      tabindex="-1"
      bind:this={overwriteDialogEl}
    >
      <h2 id="overwrite-title">{t('overwriteTitle')}</h2>
      <p>{t('confirmOverwrite')}</p>
      <div class="modal-path" title={overwritePrompt.path}>{overwritePrompt.path}</div>
      <div class="modal-actions">
        <button type="button" on:click={() => resolveOverwrite('cancel')}>{t('cancel')}</button>
        <button type="button" on:click={() => resolveOverwrite('skip')}>{t('skip')}</button>
        {#if overwritePrompt.remaining > 1}
          <button type="button" on:click={() => resolveOverwrite('replaceAll')}>{t('replaceAll')}</button>
        {/if}
        <button type="button" class="strong" on:click={() => resolveOverwrite('replace')}>{t('replace')}</button>
      </div>
    </div>
  </div>
{/if}
