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
