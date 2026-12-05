import { describe, expect, it } from 'vitest'
import { parseEncoderOptions } from './encoder-options'
import {
  cleanInputPath,
  defaultConcatOutput,
  defaultOutput,
  formatBytes,
  incompatibleInput,
  isLocalPath,
  makeSpec,
  middleTruncate,
  progressPercent,
  replaceOutputDirectory,
  validateConversion,
} from './queue'
import type { ConversionOptions } from './queue'
import { media, profile, source } from '../test/fixtures'

function options(overrides: Partial<ConversionOptions> = {}): ConversionOptions {
  return {
    mode: 'individual', profile, videoStream: null, audioStreams: [], subtitleStream: null,
    subtitleMode: 'none', trimStart: 0, trimEnd: 0, cropEnabled: false,
    crop: { x: 0, y: 0, width: 0, height: 0 }, width: 0, height: 0, frameRate: '',
    deinterlace: false, hardwareDecode: 'auto', concatOutput: '/media/joined.mp4', ...overrides,
  }
}

describe('local conversion request validation', () => {
  it('accepts local absolute paths, cleans quoted Windows paths, and maps muxer extensions properly', () => {
    expect(isLocalPath('/media/video.mp4')).toBe(true)
    expect(isLocalPath('C:\\Media\\video.mp4')).toBe(true)
    expect(cleanInputPath('"C:\\Media\\video.mp4"')).toBe('C:\\Media\\video.mp4')
    expect(cleanInputPath('  "/media/clip 1.mov"  ')).toBe('/media/clip 1.mov')
    for (const path of ['video.mp4', 'https://host/video.mp4', '//host/media.mp4', '\\\\host\\media.mp4', '/media/a\0.mp4']) expect(isLocalPath(path)).toBe(false)
    expect(defaultOutput('/media/input.mp4', 'matroska')).toBe('/media/input_converted.mkv')
    expect(defaultOutput('/media/song.wav', 'adts')).toBe('/media/song_converted.aac')
    expect(defaultOutput('/media/song.wav', 'ipod')).toBe('/media/song_converted.m4a')
    expect(defaultOutput('/media/clip.mp4', 'mpegts')).toBe('/media/clip_converted.ts')
    expect(defaultOutput('/media/clip.mp4', 'asf')).toBe('/media/clip_converted.wmv')
    expect(defaultConcatOutput('/media/part1.mp4', 'matroska')).toBe('/media/part1_concat.mkv')
    expect(replaceOutputDirectory('/media/clip_converted.mp4', '/exports')).toBe('/exports/clip_converted.mp4')
  })

  it('formats byte sizes adaptively and truncates long paths preserving filename', () => {
    expect(formatBytes(512)).toBe('512 B')
    expect(formatBytes(2048)).toBe('2.0 KiB')
    expect(formatBytes(1048576)).toBe('1.0 MiB')
    expect(formatBytes(2.5 * 1024 ** 3)).toBe('2.50 GiB')
    const longPath = '/Users/alice/Documents/Projects/2026/Footage/CameraA/final_cut_export.mp4'
    const truncated = middleTruncate(longPath, 42)
    expect(truncated.length).toBeLessThanOrEqual(42)
    expect(truncated).toContain('final_cut_export.mp4')
    expect(truncated).toContain('…')
  })

  it('keeps defaults, converts seconds to Go duration nanoseconds, and strips disabled encoder options', () => {
    const spec = makeSpec([source], options({ trimStart: 1.25, trimEnd: 10, frameRate: ' 24000/1001 ' }))
    expect(spec.trimStart).toBe(1250000000)
    expect(spec.trimEnd).toBe(10000000000)
    expect(spec.frameRate).toBe('24000/1001')
    expect(spec.subtitleStream).toBeNull()
    expect(spec.videoStream).toBeNull()
    expect(spec.audioStreams).toEqual([])
    expect(spec.crop).toBeNull()
    expect(spec.hardwareDecode).toBe('auto')
    expect(spec.overwriteConfirmed).toBe(false)

    const audioOnlySpec = makeSpec([source], options({ profile: { ...profile, video_encoder: '', video_options: { crf: '23' } } }))
    expect(audioOnlySpec.profile.video_options).toEqual({})
  })

  it('rejects source overwrites and duplicate batch destinations', () => {
    expect(validateConversion([{ ...source, output: source.path }], options())?.key).toBe('invalidOutput')
    expect(validateConversion([source, { ...source, path: '/media/other.mp4' }], options())?.key).toBe('invalidOutput')
  })

  it('checks trim, even crop & scale bounds, -2 scale, strict fractional FPS, stream copy filters, and selected streams', () => {
    expect(validateConversion([source], options({ trimStart: 120 }))?.key).toBe('invalidTrim')
    expect(validateConversion([source], options({ trimEnd: 121 }))?.key).toBe('invalidTrim')
    expect(validateConversion([source], options({ cropEnabled: true, crop: { x: 1800, y: 0, width: 200, height: 200 } }))?.key).toBe('invalidDimensions')
    expect(validateConversion([source], options({ cropEnabled: true, crop: { x: 0, y: 0, width: 101, height: 100 } }))?.key).toBe('invalidDimensions')
    expect(validateConversion([source], options({ width: 320, height: 0 }))?.key).toBe('invalidDimensions')
    expect(validateConversion([source], options({ width: 321, height: 180 }))?.key).toBe('invalidDimensions')
    expect(validateConversion([source], options({ width: -2, height: -2 }))?.key).toBe('invalidDimensions')
    expect(validateConversion([source], options({ width: 1280, height: -2 }))).toBeNull()
    expect(validateConversion([source], options({ width: -2, height: 720 }))).toBeNull()

    expect(validateConversion([source], options({ frameRate: '24/0' }))?.key).toBe('invalidFPS')
    expect(validateConversion([source], options({ frameRate: '29.97/1.001' }))?.key).toBe('invalidFPS')
    expect(validateConversion([source], options({ frameRate: ' 24000/1001 ' }))).toBeNull()

    const copyProfile = { ...profile, video_encoder: 'copy' }
    expect(validateConversion([source], options({ profile: copyProfile, deinterlace: true }))?.key).toBe('copyIncompatibleFilters')
    expect(validateConversion([source], options({ profile: copyProfile, width: 1280, height: 720 }))?.key).toBe('copyIncompatibleFilters')
    expect(validateConversion([source], options({ profile: copyProfile, subtitleMode: 'burn', subtitleStream: 2 }))?.key).toBe('copyIncompatibleFilters')
    expect(validateConversion([source], options({ profile: copyProfile, subtitleMode: 'copy', subtitleStream: 2 }))).toBeNull()

    expect(validateConversion([source], options({ audioStreams: [99] }))?.key).toBe('missingStream')
    expect(validateConversion([source], options({ subtitleMode: 'burn', subtitleStream: null }))?.key).toBe('missingStream')
    expect(validateConversion([source], options({ subtitleMode: 'copy', subtitleStream: 2, frameRate: '24000/1001', width: 320, height: 180 }))).toBeNull()
  })

  it('checks concatenate inputs matching Go sameLayout rules and rejects stream copy in concat mode', () => {
    const second = { ...source, path: '/media/second.mp4', output: '/media/second_converted.mp4' }
    expect(incompatibleInput([source, second])).toBeNull()

    // Different resolution without scale/crop is incompatible
    const conflict = { ...second, info: { ...media, streams: [{ ...media.streams[0], width: 1280 }, ...media.streams.slice(1)] } }
    expect(validateConversion([source, conflict], options({ mode: 'concatenate' }))).toEqual({ key: 'incompatible', path: second.path })

    // Different resolution WITH explicit scale is compatible (concat filter normalizes scaled output)
    expect(validateConversion([source, conflict], options({ mode: 'concatenate', width: 1280, height: 720 }))).toBeNull()

    // Different source codec + extra attached_pic/subtitle stream is compatible
    const diffCodecWithCover = {
      ...second,
      info: {
        ...media,
        streams: [
          { ...media.streams[0], codec: 'hevc', frameRate: '30/1' },
          { ...media.streams[1], codec: 'opus', sampleRate: '44100', channels: 1 },
          { index: 3, type: 'attached_pic', codec: 'mjpeg', width: 500, height: 500 },
        ],
      },
    }
    expect(validateConversion([source, diffCodecWithCover], options({ mode: 'concatenate' }))).toBeNull()

    // Audio-only profile ignores video resolution differences
    const audioOnlyProfile = { ...profile, video_encoder: '' }
    expect(validateConversion([source, conflict], options({ mode: 'concatenate', profile: audioOnlyProfile }))).toBeNull()

    // Stream copy is rejected in concatenate mode
    expect(validateConversion([source, second], options({ mode: 'concatenate', profile: { ...profile, video_encoder: 'copy' } }))?.key).toBe('concatCopyIncompatible')
    expect(validateConversion([source, second], options({ mode: 'concatenate', profile: { ...profile, audio_encoder: 'copy' } }))?.key).toBe('concatCopyIncompatible')

    expect(validateConversion([source], options({ mode: 'concatenate' }))?.key).toBe('concatMinimum')
  })

  it('computes real progress from duration values and clamps the track', () => {
    expect(progressPercent(30e9, 120e9)).toBe(25)
    expect(progressPercent(0, 0)).toBe(0)
    expect(progressPercent(200, 100)).toBe(100)
  })

  it('parses editable profile options without accepting malformed or duplicate keys', () => {
    expect(parseEncoderOptions('crf=22\npreset=slow')).toEqual({ crf: '22', preset: 'slow' })
    expect(parseEncoderOptions('crf=22\ncrf=23')).toBeNull()
    expect(parseEncoderOptions('not-an-option')).toBeNull()
  })
})
