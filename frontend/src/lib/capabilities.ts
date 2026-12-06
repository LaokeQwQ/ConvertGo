import type { Profile, SourceFile } from './types'

export interface CodecCapability {
  name: string
  codec: string
  hardware: boolean
  backend: string
}

export interface Capabilities {
  containers: string[]
  videoEncoders: CodecCapability[]
  audioEncoders: CodecCapability[]
  hardwareDecoders: CodecCapability[]
  subtitleCopy: Record<string, string[]>
  subtitleBurn: string[]
  concatSubtitles: boolean
}

export function supportedProfile(profile: Profile, capabilities: Capabilities): boolean {
  return capabilities.containers.includes(profile.container) &&
    (!profile.video_encoder || profile.video_encoder === 'copy' || capabilities.videoEncoders.some(encoder => encoder.name === profile.video_encoder)) &&
    (!profile.audio_encoder || profile.audio_encoder === 'copy' || capabilities.audioEncoders.some(encoder => encoder.name === profile.audio_encoder)) &&
    !!(profile.video_encoder || profile.audio_encoder)
}

export function subtitleSupported(sources: SourceFile[], index: number | null, supportedCodecs: readonly string[]): boolean {
  return index !== null && sources.length > 0 && sources.every(source => source.info?.streams.some(stream => stream.index === index && stream.type === 'subtitle' && supportedCodecs.includes(stream.codec)))
}

export function concatSubtitleModesAllowed(mode: 'individual' | 'concatenate', capabilities: Capabilities | null): boolean {
  return mode !== 'concatenate' || capabilities?.concatSubtitles === true
}

export function hardwareBackends(sources: SourceFile[], index: number | null, capabilities: Capabilities): string[] {
  const backends = [...new Set(capabilities.hardwareDecoders.map(decoder => decoder.backend).filter(Boolean))]
  return backends.filter(backend => sources.every(source => {
    const stream = source.info?.streams.find(item => item.type === 'video' && (index === null || index === item.index))
    return !stream || capabilities.hardwareDecoders.some(decoder =>
      decoder.backend === backend && (!decoder.codec || decoder.codec === '*' || decoder.codec === stream.codec)
    )
  }))
}

const CODEC_LABELS: Record<string, string> = {
  h264: 'H.264',
  hevc: 'HEVC',
  vp9: 'VP9',
  vp8: 'VP8',
  av1: 'AV1',
  mpeg4: 'MPEG-4',
  mpeg2video: 'MPEG-2',
  prores: 'ProRes',
  aac: 'AAC',
  mp3: 'MP3',
  opus: 'Opus',
  flac: 'FLAC',
  vorbis: 'Vorbis',
  ac3: 'AC-3',
  eac3: 'E-AC-3',
  alac: 'ALAC',
  pcm_s16le: 'PCM 16-bit',
}

const BACKEND_LABELS: Record<string, string> = {
  nvenc: 'NVENC',
  cuda: 'CUDA',
  videotoolbox: 'VideoToolbox',
  vaapi: 'VAAPI',
  qsv: 'Quick Sync',
  amf: 'AMF',
  d3d11va: 'D3D11VA',
  dxva2: 'DXVA2',
  vulkan: 'Vulkan',
  mediacodec: 'MediaCodec',
  mf: 'Media Foundation',
}

export function formatBackendName(backend: string): string {
  return BACKEND_LABELS[backend.toLowerCase()] || backend
}

export function formatEncoderLabel(encoder: CodecCapability): string {
  const codec = encoder.codec ? (CODEC_LABELS[encoder.codec.toLowerCase()] || encoder.codec.toUpperCase()) : ''
  if (encoder.hardware) {
    const backend = encoder.backend ? formatBackendName(encoder.backend) : 'GPU'
    return codec ? `${codec} · ${backend} (${encoder.name})` : `${backend} (${encoder.name})`
  }
  return codec && codec.toLowerCase() !== encoder.name.toLowerCase()
    ? `${codec} · ${encoder.name}`
    : encoder.name
}

export function encoderFamily(encoder: string): string {
  const value = encoder.trim().toLowerCase()
  if (!value) return 'none'
  if (value === 'copy') return 'copy'
  if (value.endsWith('_nvenc')) return 'nvenc'
  if (value.endsWith('_videotoolbox')) return 'videotoolbox'
  if (value.endsWith('_vaapi')) return 'vaapi'
  if (value.endsWith('_qsv')) return 'qsv'
  if (value.endsWith('_amf')) return 'amf'
  if (value.endsWith('_mf')) return 'mf'
  return value
}

export function isHardwareEncoder(encoderName: string, capabilities: Capabilities | null): boolean {
  if (!encoderName || encoderName === 'copy') return false
  const found = capabilities?.videoEncoders.find(item => item.name === encoderName)
    || capabilities?.audioEncoders.find(item => item.name === encoderName)
  if (found) return found.hardware
  return /_(nvenc|videotoolbox|vaapi|qsv|amf|mf)$/i.test(encoderName)
}

const ENCODER_TO_CODEC: Record<string, string> = {
  libx264: 'h264',
  libx264rgb: 'h264',
  libopenh264: 'h264',
  h264: 'h264',
  libx265: 'hevc',
  libkvazaar: 'hevc',
  hevc: 'hevc',
  h265: 'hevc',
  'libvpx-vp9': 'vp9',
  vp9: 'vp9',
  libvpx: 'vp8',
  vp8: 'vp8',
  libsvtav1: 'av1',
  'libaom-av1': 'av1',
  librav1e: 'av1',
  av1: 'av1',
  prores: 'prores',
  prores_ks: 'prores',
  prores_aw: 'prores',
  mpeg2video: 'mpeg2video',
  mpeg4: 'mpeg4',
  mjpeg: 'mjpeg',
}

const HARDWARE_BACKEND_PRIORITY = ['nvenc', 'videotoolbox', 'qsv', 'vaapi', 'amf', 'mf'] as const

const PREFERRED_SOFTWARE_ENCODERS: Record<string, readonly string[]> = {
  h264: ['libx264', 'libopenh264', 'libx264rgb'],
  hevc: ['libx265', 'libkvazaar'],
  vp9: ['libvpx-vp9'],
  vp8: ['libvpx'],
  av1: ['libsvtav1', 'libaom-av1', 'librav1e'],
  prores: ['prores_ks', 'prores', 'prores_aw'],
}

function canonicalVideoCodec(encoder: Pick<CodecCapability, 'name' | 'codec'>): string {
  const codec = encoder.codec.trim().toLowerCase()
  if (codec && ENCODER_TO_CODEC[codec]) return ENCODER_TO_CODEC[codec]

  const name = encoder.name.trim().toLowerCase()
  if (ENCODER_TO_CODEC[name]) return ENCODER_TO_CODEC[name]

  const stripped = name.replace(/_(nvenc|videotoolbox|vaapi|qsv|amf|mf)$/i, '')
  if (stripped && ENCODER_TO_CODEC[stripped]) return ENCODER_TO_CODEC[stripped]
  if (codec) return codec
  return stripped || name
}

function hardwareRank(encoder: CodecCapability): number {
  const backend = (encoder.backend || encoderFamily(encoder.name)).toLowerCase()
  const idx = HARDWARE_BACKEND_PRIORITY.indexOf(backend as (typeof HARDWARE_BACKEND_PRIORITY)[number])
  return idx >= 0 ? idx : HARDWARE_BACKEND_PRIORITY.length
}

function softwareRank(encoder: CodecCapability, codec: string): number {
  const preferred = PREFERRED_SOFTWARE_ENCODERS[codec]
  if (!preferred) return Number.MAX_SAFE_INTEGER
  const idx = preferred.indexOf(encoder.name.toLowerCase())
  return idx >= 0 ? idx : preferred.length
}

export function findCounterpartEncoder(encoderName: string, capabilities: Capabilities | null): CodecCapability | null {
  const trimmed = encoderName.trim()
  if (!capabilities || !trimmed || trimmed === 'copy') return null

  const current = capabilities.videoEncoders.find(item => item.name === trimmed)
  const currentIsHardware = current ? current.hardware : isHardwareEncoder(trimmed, capabilities)
  const targetCodec = canonicalVideoCodec(current ?? { name: trimmed, codec: '' })
  if (!targetCodec) return null

  const candidates = capabilities.videoEncoders.filter(
    item => item.name !== trimmed && item.hardware === !currentIsHardware && canonicalVideoCodec(item) === targetCodec,
  )
  if (candidates.length === 0) return null

  let best = candidates[0]
  let bestRank = currentIsHardware ? softwareRank(best, targetCodec) : hardwareRank(best)
  for (let i = 1; i < candidates.length; i++) {
    const candidate = candidates[i]
    const rank = currentIsHardware ? softwareRank(candidate, targetCodec) : hardwareRank(candidate)
    if (rank < bestRank) {
      best = candidate
      bestRank = rank
    }
  }
  return best
}
