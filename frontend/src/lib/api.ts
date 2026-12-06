import {
  AddJob,
  CancelAllJobs,
  CancelJob,
  CheckForUpdate,
  ClearFinishedJobs,
  DeleteProfile,
  DownloadUpdate,
  GetCapabilities,
  GetCurrentVersion,
  GetJobs,
  GetMaxConcurrency,
  GetQueueStatus,
  GetSettings,
  GetSleepInhibitionStatus,
  ListFonts,
  ListProfiles,
  PauseQueue,
  ProbeFile,
  RemoveJob,
  RetryFailedJobs,
  RetryJob,
  RevealInFolder,
  SaveProfile,
  SaveSettings,
  SelectFFmpegPath,
  SelectFiles,
  SelectOutputDirectory,
  SelectOutputFile,
  StartQueue,
} from '../../wailsjs/go/main/App.js'
import { config, model } from '../../wailsjs/go/models'
import { EventsOn } from '../../wailsjs/runtime/runtime.js'
import type { Capabilities } from './capabilities'
import type { Job, JobSpec, JobState, MediaInfo, MediaStream, Profile, Progress, QueueStatus, Release, Settings, SleepInhibitionStatus } from './types'

function normalizeStringMap(value: Record<string, string> | null | undefined): Record<string, string> {
  return value && typeof value === 'object' ? { ...value } : {}
}

function normalizeProfile(raw: Partial<Profile> | null | undefined): Profile {
  return {
    id: raw?.id ?? '',
    name: raw?.name ?? '',
    container: raw?.container ?? '',
    video_encoder: raw?.video_encoder ?? '',
    audio_encoder: raw?.audio_encoder ?? '',
    video_options: normalizeStringMap(raw?.video_options),
    audio_options: normalizeStringMap(raw?.audio_options),
  }
}

function normalizeStream(raw: Partial<MediaStream>): MediaStream {
  return {
    index: raw.index ?? 0,
    type: raw.type ?? '',
    codec: raw.codec ?? '',
    language: raw.language,
    width: raw.width,
    height: raw.height,
    frameRate: raw.frameRate,
    channels: raw.channels,
    sampleRate: raw.sampleRate,
  }
}

function normalizeMediaInfo(raw: Partial<MediaInfo> | null | undefined): MediaInfo {
  return {
    path: raw?.path ?? '',
    name: raw?.name ?? '',
    container: raw?.container ?? '',
    durationSeconds: Number.isFinite(raw?.durationSeconds) ? Number(raw?.durationSeconds) : 0,
    sizeBytes: Number.isFinite(raw?.sizeBytes) ? Number(raw?.sizeBytes) : 0,
    streams: Array.isArray(raw?.streams) ? raw.streams.map(normalizeStream) : [],
  }
}

function normalizeProgress(raw: Partial<Progress> | null | undefined): Progress {
  return {
    frame: Number.isFinite(raw?.frame) ? Number(raw?.frame) : 0,
    outTime: Number.isFinite(raw?.outTime) ? Number(raw?.outTime) : 0,
    totalDuration: Number.isFinite(raw?.totalDuration) ? Number(raw?.totalDuration) : 0,
    speed: Number.isFinite(raw?.speed) ? Number(raw?.speed) : 0,
  }
}

function normalizeJobSpec(raw: Partial<JobSpec> | null | undefined): JobSpec {
  const mode = raw?.mode === 'concatenate' ? 'concatenate' : 'individual'
  const subtitleMode = raw?.subtitleMode === 'copy' || raw?.subtitleMode === 'burn' ? raw.subtitleMode : 'none'
  return {
    inputs: Array.isArray(raw?.inputs) ? [...raw.inputs] : [],
    outputPath: raw?.outputPath ?? '',
    mode,
    overwriteConfirmed: Boolean(raw?.overwriteConfirmed),
    profile: normalizeProfile(raw?.profile),
    videoStream: raw?.videoStream ?? null,
    audioStreams: Array.isArray(raw?.audioStreams) ? [...raw.audioStreams] : [],
    subtitleStream: raw?.subtitleStream ?? null,
    subtitleMode,
    trimStart: Number.isFinite(raw?.trimStart) ? Number(raw?.trimStart) : 0,
    trimEnd: Number.isFinite(raw?.trimEnd) ? Number(raw?.trimEnd) : 0,
    crop: raw?.crop ? { ...raw.crop } : null,
    width: Number.isFinite(raw?.width) ? Number(raw?.width) : 0,
    height: Number.isFinite(raw?.height) ? Number(raw?.height) : 0,
    frameRate: raw?.frameRate ?? '',
    deinterlace: Boolean(raw?.deinterlace),
    hardwareDecode: raw?.hardwareDecode ?? 'auto',
    encoderOptions: normalizeStringMap(raw?.encoderOptions),
  }
}

function normalizeJobState(value: unknown): JobState {
  switch (value) {
    case 'queued':
    case 'probing':
    case 'running':
    case 'completed':
    case 'failed':
    case 'cancelled':
      return value
    default:
      return 'queued'
  }
}

function normalizeOptionalMetric(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : undefined
}

function normalizeQueueStatus(raw: Partial<QueueStatus> | null | undefined): QueueStatus {
  return {
    started: Boolean(raw?.started),
    paused: Boolean(raw?.paused),
  }
}

export function normalizeJob(raw: Partial<Job> | null | undefined): Job {
  const normalized: Job = {
    id: raw?.id ?? '',
    spec: normalizeJobSpec(raw?.spec),
    state: normalizeJobState(raw?.state),
    progress: normalizeProgress(raw?.progress),
    error: raw?.error ?? '',
  }
  const inputSizeBytes = normalizeOptionalMetric(raw?.inputSizeBytes)
  const outputSizeBytes = normalizeOptionalMetric(raw?.outputSizeBytes)
  const elapsedMs = normalizeOptionalMetric(raw?.elapsedMs)
  if (inputSizeBytes !== undefined) normalized.inputSizeBytes = inputSizeBytes
  if (outputSizeBytes !== undefined) normalized.outputSizeBytes = outputSizeBytes
  if (elapsedMs !== undefined) normalized.elapsedMs = elapsedMs
  return normalized
}

function normalizeSettings(raw: Partial<Settings> | null | undefined): Settings {
  const locale = raw?.locale === 'en-US' ? 'en-US' : 'zh-CN'
  const theme = raw?.theme === 'light' || raw?.theme === 'dark' ? raw.theme : 'system'
  const updateSource = raw?.update_source === 'mirror' ? 'mirror' : 'github'
  return {
    locale,
    theme,
    accent_hex: raw?.accent_hex ?? '',
    font_family: raw?.font_family ?? '',
    ffmpeg_path: raw?.ffmpeg_path ?? '',
    max_concurrent_jobs: Number.isInteger(raw?.max_concurrent_jobs) ? Number(raw?.max_concurrent_jobs) : 1,
    prevent_sleep: Boolean(raw?.prevent_sleep),
    update_source: updateSource,
    update_mirror_url: raw?.update_mirror_url ?? '',
    auto_check_updates: Boolean(raw?.auto_check_updates),
  }
}

function normalizeRelease(raw: Partial<Release> | null | undefined): Release {
  return {
    version: raw?.version ?? '',
    assets: Array.isArray(raw?.assets) ? raw.assets : [],
    signature: raw?.signature ?? '',
  }
}

function toWailsJobSpec(spec: JobSpec): model.JobSpec {
  return model.JobSpec.createFrom({
    ...spec,
    videoStream: spec.videoStream ?? undefined,
    subtitleStream: spec.subtitleStream ?? undefined,
    crop: spec.crop ?? undefined,
    profile: config.Profile.createFrom(spec.profile),
  })
}

export const api = {
  selectFiles: async (): Promise<string[]> => (await SelectFiles()) ?? [],
  selectFFmpegPath: async (): Promise<string> => (await SelectFFmpegPath()) ?? '',
  selectOutputDirectory: async (): Promise<string> => (typeof SelectOutputDirectory === 'function' ? ((await SelectOutputDirectory()) ?? '') : ''),
  selectOutputFile: async (defaultDir: string, defaultName: string): Promise<string> =>
    (typeof SelectOutputFile === 'function' ? ((await SelectOutputFile(defaultDir, defaultName)) ?? '') : ''),
  revealInFolder: async (path: string): Promise<void> => {
    if (typeof RevealInFolder === 'function') await RevealInFolder(path)
  },
  probeFile: async (path: string): Promise<MediaInfo> => normalizeMediaInfo(await ProbeFile(path)),
  addJob: async (spec: JobSpec): Promise<Job> => normalizeJob(await AddJob(toWailsJobSpec(spec)) as Partial<Job>),
  retryJob: async (id: string): Promise<Job> => {
    if (typeof RetryJob !== 'function') throw new Error('Retry is unavailable')
    return normalizeJob(await RetryJob(id) as Partial<Job>)
  },
  retryFailedJobs: async (): Promise<number> => {
    if (typeof RetryFailedJobs !== 'function') return 0
    const count = await RetryFailedJobs()
    return Number.isInteger(count) && count > 0 ? count : 0
  },
  getJobs: async (): Promise<Job[]> => ((await GetJobs()) ?? []).map(item => normalizeJob(item as Partial<Job>)),
  getQueueStatus: async (): Promise<QueueStatus> =>
    typeof GetQueueStatus === 'function'
      ? normalizeQueueStatus(await GetQueueStatus() as Partial<QueueStatus>)
      : { started: false, paused: false },
  startQueue: async (): Promise<void> => StartQueue(),
  pauseQueue: async (): Promise<void> => {
    if (typeof PauseQueue === 'function') await PauseQueue()
  },
  cancelJob: async (id: string): Promise<void> => CancelJob(id),
  cancelAllJobs: async (): Promise<void> => {
    if (typeof CancelAllJobs === 'function') await CancelAllJobs()
  },
  clearFinishedJobs: async (): Promise<number> =>
    (typeof ClearFinishedJobs === 'function' ? ((await ClearFinishedJobs()) ?? 0) : 0),
  removeJob: async (id: string): Promise<void> => RemoveJob(id),
  getSettings: async (): Promise<Settings> => normalizeSettings(await GetSettings() as Partial<Settings>),
  saveSettings: async (settings: Settings): Promise<void> => SaveSettings(config.Settings.createFrom(settings)),
  getMaxConcurrency: async (): Promise<number> => {
    if (typeof GetMaxConcurrency !== 'function') return 0
    const value = await GetMaxConcurrency()
    return Number.isInteger(value) && value > 0 ? value : 0
  },
  listProfiles: async (): Promise<Profile[]> => ((await ListProfiles()) ?? []).map(item => normalizeProfile(item)),
  saveProfile: async (profile: Profile): Promise<void> => SaveProfile(config.Profile.createFrom(profile)),
  deleteProfile: async (id: string): Promise<void> => {
    if (typeof DeleteProfile === 'function') await DeleteProfile(id)
  },
  listFonts: async (): Promise<string[]> => (await ListFonts()) ?? [],
  getCurrentVersion: async (): Promise<string> => (await GetCurrentVersion()) ?? '',
  getCapabilities: async (): Promise<Capabilities> => {
    const detected = await GetCapabilities()
    return {
      containers: detected?.containers ?? [],
      videoEncoders: detected?.videoEncoders ?? [],
      audioEncoders: detected?.audioEncoders ?? [],
      hardwareDecoders: detected?.hardwareDecoders ?? [],
      subtitleCopy: detected?.subtitleCopy ?? {},
      subtitleBurn: detected?.subtitleBurn ?? [],
      concatSubtitles: Boolean(detected?.concatSubtitles),
    }
  },
  getSleepInhibitionStatus: async (): Promise<SleepInhibitionStatus> => {
    const status = await GetSleepInhibitionStatus()
    return { active: Boolean(status?.active), error: status?.error ?? '' }
  },
  checkForUpdate: async (): Promise<Release> => normalizeRelease(await CheckForUpdate()),
  downloadUpdate: async (version: string): Promise<string> => (await DownloadUpdate(version)) ?? '',
}

export function subscribeJobs(onJob: (job: Job) => void, onProgress: (id: string, progress: Progress) => void): () => void {
  const offChanged = EventsOn('job:changed', (raw: unknown) => {
    if (raw && typeof raw === 'object') onJob(normalizeJob(raw as Partial<Job>))
  })
  const offProgress = EventsOn('job:progress', (event: { jobID?: string; progress?: Partial<Progress> } | null) => {
    if (event?.jobID && event.progress) onProgress(event.jobID, normalizeProgress(event.progress))
  })
  return () => {
    offChanged?.()
    offProgress?.()
  }
}

export function subscribeQueueStatus(onStatus: (status: QueueStatus) => void): () => void {
  const offStatus = EventsOn('queue:status', (raw: unknown) => {
    if (raw && typeof raw === 'object') onStatus(normalizeQueueStatus(raw as Partial<QueueStatus>))
  })
  return () => {
    offStatus?.()
  }
}

export function subscribeFiles(onFiles: (paths: string[]) => void): () => void {
  const offFiles = EventsOn('files:dropped', (paths: unknown) => {
    onFiles(Array.isArray(paths) ? paths.filter((item): item is string => typeof item === 'string') : [])
  })
  return () => {
    offFiles?.()
  }
}

export function setWindowTitle(title: string): void {
  if (typeof document !== 'undefined') document.title = title
  if (typeof window === 'undefined') return
  const runtime = (window as unknown as { runtime?: Record<string, unknown> }).runtime
  if (typeof runtime?.WindowSetTitle === 'function') {
    ;(runtime.WindowSetTitle as (value: string) => void)(title)
  }
}

export function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}
