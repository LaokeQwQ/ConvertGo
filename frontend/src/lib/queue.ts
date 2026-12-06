import { normalizeEncoderOptionKey } from './encoder-options'
import type { MessageKey } from './i18n'
import type { CropRect, JobSpec, MediaInfo, Profile, SourceFile } from './types'

export interface ConversionOptions {
  mode: JobSpec['mode']
  profile: Profile | undefined
  videoStream: number | null
  audioStreams: number[]
  subtitleStream: number | null
  subtitleMode: JobSpec['subtitleMode']
  trimStart: number
  trimEnd: number
  cropEnabled: boolean
  crop: CropRect
  width: number
  height: number
  frameRate: string
  deinterlace: boolean
  hardwareDecode: string
  concatOutput: string
}

const CONTAINER_EXTENSIONS: Record<string, string> = {
  matroska: 'mkv',
  ipod: 'm4a',
  adts: 'aac',
  mpegts: 'ts',
  ogg: 'ogg',
  opus: 'opus',
  flv: 'flv',
  asf: 'wmv',
  mov: 'mov',
  mp4: 'mp4',
  webm: 'webm',
  mp3: 'mp3',
  flac: 'flac',
  wav: 'wav',
  aiff: 'aiff',
  caf: 'caf',
  '3gp': '3gp',
  m4v: 'm4v',
  f4v: 'f4v',
  ogv: 'ogv',
  oga: 'oga',
}

export function containerExtension(container: string): string {
  return CONTAINER_EXTENSIONS[container.toLowerCase()] || container
}

export function cleanInputPath(raw: string): string {
  const trimmed = raw.trim()
  if (trimmed.length >= 2) {
    const first = trimmed[0]
    const last = trimmed[trimmed.length - 1]
    if ((first === '"' && last === '"') || (first === '\'' && last === '\'')) {
      return trimmed.slice(1, -1).trim()
    }
  }
  return trimmed
}

export function isLocalPath(path: string): boolean {
  return !path.includes('\0') && !path.startsWith('//') && (path.startsWith('/') || /^[a-z]:[\\/]/i.test(path))
}

export function fileName(path: string): string {
  return path.split(/[\\/]/).pop() || path
}

export function parentDirectory(path: string): string {
  const idx = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'))
  if (idx < 0) return ''
  if (idx === 0) return '/'
  if (idx === 2 && /^[a-z]:/i.test(path)) return path.slice(0, 3)
  return path.slice(0, idx)
}

export function replaceOutputDirectory(outputPath: string, directory: string): string {
  const cleanDir = directory.trim().replace(/[\\/]+$/, '')
  if (!cleanDir) return outputPath
  const sep = cleanDir.includes('\\') && !cleanDir.includes('/') ? '\\' : '/'
  const name = fileName(outputPath)
  return `${cleanDir}${sep}${name}`
}

export function defaultOutput(path: string, container: string): string {
  const extension = containerExtension(container)
  const basename = fileName(path)
  const suffix = filepathExtension(basename)
  const stem = suffix ? basename.slice(0, -suffix.length) : basename
  return `${path.slice(0, path.length - basename.length)}${stem}_converted.${extension}`
}

export function defaultConcatOutput(path: string, container: string): string {
  const extension = containerExtension(container)
  const basename = fileName(path)
  const suffix = filepathExtension(basename)
  const stem = suffix ? basename.slice(0, -suffix.length) : basename
  return `${path.slice(0, path.length - basename.length)}${stem}_concat.${extension}`
}

function filepathExtension(name: string): string {
  const dot = name.lastIndexOf('.')
  return dot > 0 ? name.slice(dot) : ''
}

export function pathKey(path: string): string {
  return /^[a-z]:/i.test(path) ? path.replace(/\\/g, '/').toLowerCase() : path
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B'
  if (bytes < 1024) return `${Math.round(bytes)} B`
  if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KiB`
  if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MiB`
  return `${(bytes / 1024 ** 3).toFixed(2)} GiB`
}

export function middleTruncate(path: string, maxLength = 68): string {
  if (path.length <= maxLength) return path
  const name = fileName(path)
  if (name.length + 6 >= maxLength) {
    const keepStart = Math.max(8, Math.floor((maxLength - 1) * 0.45))
    const keepEnd = Math.max(8, maxLength - 1 - keepStart)
    return `${path.slice(0, keepStart)}…${path.slice(-keepEnd)}`
  }
  const sepIndex = path.length - name.length - 1
  const sep = sepIndex >= 0 ? path[sepIndex] : '/'
  const prefixBudget = Math.max(6, maxLength - name.length - 2)
  return `${path.slice(0, prefixBudget)}…${sep}${name}`
}

type LayoutOptions = Pick<
  ConversionOptions,
  'profile' | 'videoStream' | 'audioStreams' | 'cropEnabled' | 'width' | 'height'
>

function selectedVideoStream(info: MediaInfo, videoStream: number | null) {
  return info.streams.find(stream => stream.type === 'video' && (videoStream === null || stream.index === videoStream)) ?? null
}

function selectedAudioCount(info: MediaInfo, audioStreams: readonly number[]): number {
  if (audioStreams.length > 0) {
    let count = 0
    for (const index of audioStreams) {
      if (info.streams.some(stream => stream.type === 'audio' && stream.index === index)) {
        count++
      }
    }
    return count
  }
  return info.streams.some(stream => stream.type === 'audio') ? 1 : 0
}

function sameConcatLayout(first: MediaInfo, candidate: MediaInfo, options?: Partial<LayoutOptions>): boolean {
  const checkVideo = options?.profile ? options.profile.video_encoder.trim() !== '' : true
  const checkAudio = options?.profile ? options.profile.audio_encoder.trim() !== '' : true
  const videoStream = options?.videoStream ?? null
  const audioStreams = options?.audioStreams ?? []
  const width = Number(options?.width ?? 0) || 0
  const height = Number(options?.height ?? 0) || 0
  const cropEnabled = Boolean(options?.cropEnabled)

  if (checkVideo) {
    const vA = selectedVideoStream(first, videoStream)
    const vB = selectedVideoStream(candidate, videoStream)
    if ((vA === null) !== (vB === null)) return false
    if (vA !== null && vB !== null && width === 0 && height === 0 && !cropEnabled) {
      if ((vA.width || 0) !== (vB.width || 0) || (vA.height || 0) !== (vB.height || 0)) {
        return false
      }
    }
  }
  if (checkAudio) {
    if (selectedAudioCount(first, audioStreams) !== selectedAudioCount(candidate, audioStreams)) {
      return false
    }
  }
  return true
}

export function incompatibleInputs(sources: SourceFile[], options?: Partial<LayoutOptions>): Set<string> {
  const bad = new Set<string>()
  if (sources.length < 2 || !sources[0].info) return bad
  const first = sources[0].info
  for (const source of sources.slice(1)) {
    if (source.info && !sameConcatLayout(first, source.info, options)) {
      bad.add(source.path)
    }
  }
  return bad
}

export function incompatibleInput(sources: SourceFile[], options?: Partial<LayoutOptions>): string | null {
  const bad = incompatibleInputs(sources, options)
  for (const source of sources.slice(1)) {
    if (bad.has(source.path)) return source.path
  }
  return null
}

function validScaleDimension(value: number): boolean {
  if (!Number.isInteger(value)) return false
  if (value === 0 || value === -2) return true
  return value >= 2 && value % 2 === 0
}

function validFrameRate(raw: string): boolean {
  const fps = raw.trim()
  if (!fps) return true
  const parts = fps.split('/')
  if (parts.length === 2) {
    return /^\d+$/.test(parts[0]) && /^\d+$/.test(parts[1]) && Number(parts[0]) > 0 && Number(parts[1]) > 0
  }
  if (parts.length === 1) {
    return /^\d+(?:\.\d+)?$/.test(fps) && Number.isFinite(Number(fps)) && Number(fps) > 0
  }
  return false
}

export interface FormError {
  key: MessageKey
  path?: string
}

export function validateConversion(sources: SourceFile[], options: ConversionOptions): FormError | null {
  if (!options.profile) return { key: 'invalidProfile' }
  if (!sources.length || sources.some(source => source.state !== 'ready' || !source.info)) return { key: 'invalidPaths' }
  if (options.mode === 'concatenate') {
    if (options.profile.video_encoder === 'copy' || options.profile.audio_encoder === 'copy') {
      return { key: 'concatCopyIncompatible' }
    }
    if (sources.length < 2) return { key: 'concatMinimum' }
    const path = incompatibleInput(sources, options)
    if (path) return { key: 'incompatible', path }
  }
  const outputs = options.mode === 'concatenate' ? [options.concatOutput.trim()] : sources.map(source => source.output.trim())
  const inputs = new Set(sources.map(source => pathKey(source.path)))
  const outputKeys = outputs.map(pathKey)
  if (outputs.some(path => !isLocalPath(path) || inputs.has(pathKey(path))) || new Set(outputKeys).size !== outputKeys.length) {
    return { key: 'invalidOutput' }
  }
  const trimStart = Number(options.trimStart)
  const trimEnd = Number(options.trimEnd)
  if (![trimStart, trimEnd].every(value => Number.isFinite(value) && value >= 0) ||
    (trimEnd !== 0 && trimEnd <= trimStart) ||
    sources.some(source => source.info && source.info.durationSeconds > 0 && (trimStart >= source.info.durationSeconds || trimEnd > source.info.durationSeconds))) {
    return { key: 'invalidTrim' }
  }
  const width = Number(options.width)
  const height = Number(options.height)
  if (options.profile.video_encoder === 'copy') {
    const hasVideoFilters = options.cropEnabled || width !== 0 || height !== 0 || options.deinterlace || options.frameRate.trim() !== '' || options.subtitleMode === 'burn'
    if (hasVideoFilters) {
      return { key: 'copyIncompatibleFilters' }
    }
  }
  if (!validScaleDimension(width) || !validScaleDimension(height) || (width === 0) !== (height === 0) || (width === -2 && height === -2)) {
    return { key: 'invalidDimensions' }
  }
  if (options.cropEnabled) {
    const x = Number(options.crop.x)
    const y = Number(options.crop.y)
    const cropWidth = Number(options.crop.width)
    const cropHeight = Number(options.crop.height)
    if (![x, y, cropWidth, cropHeight].every(Number.isInteger) || x < 0 || y < 0 || cropWidth <= 0 || cropHeight <= 0 || cropWidth % 2 !== 0 || cropHeight % 2 !== 0) {
      return { key: 'invalidDimensions' }
    }
    if (sources.some(source => {
      const video = source.info?.streams.find(stream => stream.type === 'video' && (options.videoStream === null || stream.index === options.videoStream))
      return !video || cropWidth > (video.width || 0) - x || cropHeight > (video.height || 0) - y
    })) {
      return { key: 'invalidDimensions' }
    }
  }
  if (!validFrameRate(options.frameRate)) return { key: 'invalidFPS' }
  for (const source of sources) {
    const streams = source.info!.streams
    if ((options.videoStream !== null && !streams.some(stream => stream.type === 'video' && stream.index === options.videoStream)) ||
      options.audioStreams.some(index => !streams.some(stream => stream.type === 'audio' && stream.index === index)) ||
      (options.subtitleMode !== 'none' && (options.subtitleStream === null || !streams.some(stream => stream.type === 'subtitle' && stream.index === options.subtitleStream)))) {
      return { key: 'missingStream', path: source.path }
    }
  }
  return null
}

export function makeSpec(sources: SourceFile[], options: ConversionOptions): JobSpec {
  const rawProfile = options.profile!
  const profile: Profile = {
    ...rawProfile,
    video_options: rawProfile.video_encoder && rawProfile.video_encoder !== 'copy' ? { ...(rawProfile.video_options || {}) } : {},
    audio_options: rawProfile.audio_encoder && rawProfile.audio_encoder !== 'copy' ? { ...(rawProfile.audio_options || {}) } : {},
  }
  return {
    inputs: sources.map(source => source.path),
    outputPath: (options.mode === 'concatenate' ? options.concatOutput : sources[0].output).trim(),
    mode: options.mode,
    overwriteConfirmed: false,
    profile,
    videoStream: options.videoStream,
    audioStreams: [...options.audioStreams],
    subtitleStream: options.subtitleMode === 'none' ? null : options.subtitleStream,
    subtitleMode: options.subtitleMode,
    trimStart: Math.round((Number(options.trimStart) || 0) * 1e9),
    trimEnd: Math.round((Number(options.trimEnd) || 0) * 1e9),
    crop: options.cropEnabled ? {
      x: Number(options.crop.x) || 0,
      y: Number(options.crop.y) || 0,
      width: Number(options.crop.width) || 0,
      height: Number(options.crop.height) || 0,
    } : null,
    width: Number(options.width) || 0,
    height: Number(options.height) || 0,
    frameRate: options.frameRate.trim(),
    deinterlace: options.deinterlace,
    hardwareDecode: options.hardwareDecode,
    encoderOptions: {},
  }
}

export function formatTime(seconds: number): string {
  const safe = Math.max(0, Math.floor(seconds || 0))
  return `${Math.floor(safe / 3600).toString().padStart(2, '0')}:${Math.floor(safe / 60 % 60).toString().padStart(2, '0')}:${(safe % 60).toString().padStart(2, '0')}`
}

export function progressPercent(outTime: number, totalDuration: number): number {
  return totalDuration > 0 ? Math.max(0, Math.min(100, outTime / totalDuration * 100)) : 0
}

export function formatContainerLabel(container: string, filePath?: string): string {
  const tokens = container
    .split(',')
    .map(token => token.trim().toLowerCase())
    .filter(Boolean)
  if (tokens.length === 0) return ''

  const ext = filePath ? filepathExtension(fileName(filePath)).slice(1).toLowerCase() : ''
  if (ext) {
    const matched = tokens.find(token => token === ext || containerExtension(token).toLowerCase() === ext)
    if (matched) return ext.toUpperCase()
  }

  const firstClean = tokens.find(token => /^[a-z0-9_-]+$/i.test(token)) ?? tokens[0]
  return containerExtension(firstClean).toUpperCase()
}

export function formatCompressionDelta(
  inputBytes?: number,
  outputBytes?: number,
): { input: string; output: string; deltaPercent: number } | null {
  if (
    typeof inputBytes !== 'number' ||
    typeof outputBytes !== 'number' ||
    !Number.isFinite(inputBytes) ||
    !Number.isFinite(outputBytes) ||
    inputBytes <= 0 ||
    outputBytes <= 0
  ) {
    return null
  }
  const rounded = Math.round(((outputBytes - inputBytes) / inputBytes) * 100)
  return {
    input: formatBytes(inputBytes),
    output: formatBytes(outputBytes),
    deltaPercent: rounded === 0 ? 0 : rounded,
  }
}

export function formatElapsedMs(ms?: number): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return ''
  if (ms < 1000) return '<1s'
  return formatTime(ms / 1000)
}

export type QualityTier = 'high' | 'balanced' | 'compact'

export interface QualityParamSpec {
  key: string
  values: Record<QualityTier, string>
}

export function qualityParamForEncoder(encoder: string): QualityParamSpec | null {
  const normalized = encoder.trim().toLowerCase()
  if (!normalized || normalized === 'copy') return null
  if (normalized === 'libx264') {
    return { key: 'crf', values: { high: '18', balanced: '23', compact: '28' } }
  }
  if (normalized === 'libx265') {
    return { key: 'crf', values: { high: '22', balanced: '28', compact: '32' } }
  }
  if (normalized === 'libvpx-vp9') {
    return { key: 'crf', values: { high: '26', balanced: '32', compact: '38' } }
  }
  if (normalized.endsWith('_nvenc')) {
    return { key: 'cq', values: { high: '19', balanced: '24', compact: '30' } }
  }
  if (normalized.endsWith('_qsv')) {
    return { key: 'global_quality', values: { high: '20', balanced: '25', compact: '30' } }
  }
  if (normalized === 'h264_vaapi' || normalized === 'hevc_vaapi') {
    return { key: 'qp', values: { high: '20', balanced: '25', compact: '30' } }
  }
  if (normalized.endsWith('_videotoolbox')) {
    return { key: 'q:v', values: { high: '72', balanced: '60', compact: '48' } }
  }
  return null
}

function findOptionValue(optionsText: string, targetKey: string): string | null {
  const normalizedTarget = normalizeEncoderOptionKey(targetKey)
  let found: string | null = null
  for (const rawLine of optionsText.split(/\r?\n/)) {
    const trimmed = rawLine.trim()
    if (!trimmed) continue
    const separator = trimmed.indexOf('=')
    if (separator <= 0) continue
    if (normalizeEncoderOptionKey(trimmed.slice(0, separator)) !== normalizedTarget) continue
    const value = trimmed.slice(separator + 1).trim()
    if (found !== null) return null
    found = value || null
  }
  return found
}

function upsertOptionLine(optionsText: string, targetKey: string, value: string): string {
  const normalizedTarget = normalizeEncoderOptionKey(targetKey)
  const trimmedValue = value.trim()
  const replacement = trimmedValue ? `${targetKey}=${trimmedValue}` : ''
  const result: string[] = []
  let replaced = false
  for (const rawLine of optionsText.split(/\r?\n/)) {
    const trimmed = rawLine.trim()
    if (!trimmed) continue
    const separator = trimmed.indexOf('=')
    if (separator > 0 && normalizeEncoderOptionKey(trimmed.slice(0, separator)) === normalizedTarget) {
      if (!replaced && replacement) {
        result.push(replacement)
        replaced = true
      }
      continue
    }
    result.push(trimmed)
  }
  if (!replaced && replacement) result.push(replacement)
  return result.join('\n')
}

export function detectQualityTier(encoder: string, optionsText: string): QualityTier | null {
  const param = qualityParamForEncoder(encoder)
  if (!param) return null
  const value = findOptionValue(optionsText, param.key)
  if (value === null) return null
  if (value === param.values.high) return 'high'
  if (value === param.values.balanced) return 'balanced'
  if (value === param.values.compact) return 'compact'
  return null
}

export function applyQualityTier(encoder: string, optionsText: string, tier: QualityTier): string {
  const param = qualityParamForEncoder(encoder)
  if (!param) return optionsText
  return upsertOptionLine(optionsText, param.key, param.values[tier])
}

export function detectAudioBitrate(optionsText: string): string | null {
  const value = findOptionValue(optionsText, 'b:a')
  return value ? value.toLowerCase() : null
}

export function applyAudioBitrate(optionsText: string, bitrate: string): string {
  return upsertOptionLine(optionsText, 'b:a', bitrate)
}

export const RESOLUTION_PRESETS = [
  { id: 'original', width: 0, height: 0 },
  { id: '2160p', width: -2, height: 2160 },
  { id: '1080p', width: -2, height: 1080 },
  { id: '720p', width: -2, height: 720 },
  { id: '480p', width: -2, height: 480 },
] as const

export type ResolutionPreset = (typeof RESOLUTION_PRESETS)[number]
