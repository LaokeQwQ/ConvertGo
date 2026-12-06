import { describe, expect, it } from 'vitest'
import { concatSubtitleModesAllowed, encoderFamily, findCounterpartEncoder, formatEncoderLabel, hardwareBackends, subtitleSupported, supportedProfile } from './capabilities'
import { capabilities, media, profile, source } from '../test/fixtures'

describe('runtime feature gating', () => {
  it('hides profiles when a required encoder is absent and permits lossless stream copy', () => {
    expect(supportedProfile(profile, capabilities)).toBe(true)
    expect(supportedProfile({ ...profile, video_encoder: 'h264_nvenc' }, capabilities)).toBe(false)
    expect(supportedProfile({ ...profile, audio_encoder: '' }, capabilities)).toBe(true)
    expect(supportedProfile({ ...profile, video_encoder: 'copy', audio_encoder: 'copy' }, capabilities)).toBe(true)
    expect(supportedProfile({ ...profile, container: 'webm' }, capabilities)).toBe(false)
  })
  it('only enables subtitle modes supported by every selected input', () => {
    expect(subtitleSupported([source], 2, capabilities.subtitleCopy.mp4)).toBe(true)
    expect(subtitleSupported([source], 2, [])).toBe(false)
    expect(subtitleSupported([source], null, capabilities.subtitleBurn)).toBe(false)
    const incompatible = { ...source, info: { ...media, streams: [{ index: 2, type: 'subtitle', codec: 'dvd_subtitle' }] } }
    expect(subtitleSupported([source, incompatible], 2, capabilities.subtitleBurn)).toBe(false)
  })
  it('disables both subtitle modes when concatenation cannot carry subtitles', () => {
    expect(concatSubtitleModesAllowed('individual', capabilities)).toBe(true)
    expect(concatSubtitleModesAllowed('concatenate', capabilities)).toBe(false)
    expect(concatSubtitleModesAllowed('concatenate', { ...capabilities, concatSubtitles: true })).toBe(true)
  })
  it('only offers probed decoder backends that cover the input codecs or generic hwaccels', () => {
    const detected = { ...capabilities, hardwareDecoders: [
      { name: 'h264', codec: 'h264', hardware: true, backend: 'videotoolbox' },
      { name: 'hevc', codec: 'hevc', hardware: true, backend: 'other' },
      { name: 'vaapi', codec: '', hardware: true, backend: 'vaapi' },
    ] }
    expect(hardwareBackends([source], null, detected)).toEqual(['videotoolbox', 'vaapi'])
    expect(hardwareBackends([source], null, capabilities)).toEqual([])
  })
  it('categorizes encoder families and formats readable labels', () => {
    expect(encoderFamily('h264_nvenc')).toBe('nvenc')
    expect(encoderFamily('hevc_nvenc')).toBe('nvenc')
    expect(encoderFamily('libx264')).toBe('libx264')
    expect(encoderFamily('copy')).toBe('copy')
    expect(encoderFamily('')).toBe('none')
    expect(formatEncoderLabel({ name: 'h264_nvenc', codec: 'h264', hardware: true, backend: 'nvenc' })).toBe('H.264 · NVENC (h264_nvenc)')
    expect(formatEncoderLabel({ name: 'libx264', codec: 'h264', hardware: false, backend: '' })).toBe('H.264 · libx264')
  })

  it('finds best hardware/software counterpart encoder for both canonical and Go-classified codecs', () => {
    const multiCaps = {
      ...capabilities,
      videoEncoders: [
        { name: 'libopenh264', codec: 'libopenh264', hardware: false, backend: '' },
        { name: 'libx264', codec: 'libx264', hardware: false, backend: '' },
        { name: 'h264_vaapi', codec: 'h264', hardware: true, backend: 'vaapi' },
        { name: 'h264_nvenc', codec: 'h264', hardware: true, backend: 'nvenc' },
        { name: 'h264_qsv', codec: 'h264', hardware: true, backend: 'qsv' },
        { name: 'libx265', codec: 'libx265', hardware: false, backend: '' },
        { name: 'hevc_videotoolbox', codec: 'hevc', hardware: true, backend: 'videotoolbox' },
        { name: 'libvpx-vp9', codec: 'libvpx-vp9', hardware: false, backend: '' },
        { name: 'vp9_qsv', codec: 'vp9', hardware: true, backend: 'qsv' },
        { name: 'libaom-av1', codec: 'libaom-av1', hardware: false, backend: '' },
        { name: 'libsvtav1', codec: 'libsvtav1', hardware: false, backend: '' },
        { name: 'av1_amf', codec: 'av1', hardware: true, backend: 'amf' },
      ],
    }

    // Software -> best hardware by backend priority (nvenc > videotoolbox > qsv > vaapi > amf)
    expect(findCounterpartEncoder('libx264', multiCaps)?.name).toBe('h264_nvenc')
    expect(findCounterpartEncoder('libx265', multiCaps)?.name).toBe('hevc_videotoolbox')
    expect(findCounterpartEncoder('libvpx-vp9', multiCaps)?.name).toBe('vp9_qsv')
    expect(findCounterpartEncoder('libsvtav1', multiCaps)?.name).toBe('av1_amf')

    // Hardware -> best software encoder
    expect(findCounterpartEncoder('h264_nvenc', multiCaps)?.name).toBe('libx264')
    expect(findCounterpartEncoder('h264_vaapi', multiCaps)?.name).toBe('libx264')
    expect(findCounterpartEncoder('hevc_videotoolbox', multiCaps)?.name).toBe('libx265')
    expect(findCounterpartEncoder('av1_amf', multiCaps)?.name).toBe('libsvtav1')

    // Missing hardware encoder still resolves its software counterpart
    expect(findCounterpartEncoder('h264_nvenc', capabilities)?.name).toBe('libx264')

    // Edge cases: no counterpart, copy, blank, null capabilities
    expect(findCounterpartEncoder('libx264', capabilities)).toBeNull()
    expect(findCounterpartEncoder('copy', multiCaps)).toBeNull()
    expect(findCounterpartEncoder('', multiCaps)).toBeNull()
    expect(findCounterpartEncoder('libx264', null)).toBeNull()
  })
})
