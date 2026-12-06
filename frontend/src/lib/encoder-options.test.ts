import { describe, expect, it } from 'vitest'
import { isReservedEncoderOption, normalizeEncoderOptionKey, parseEncoderOptions } from './encoder-options'

describe('encoder options parsing and reserved flag rejection', () => {
  it('parses valid encoder options cleanly', () => {
    expect(parseEncoderOptions('crf=22\npreset=slow\nmovflags=+faststart')).toEqual({
      crf: '22',
      preset: 'slow',
      movflags: '+faststart',
    })
    expect(parseEncoderOptions('')).toEqual({})
  })

  it('rejects empty-after-trim keys such as dashes only', () => {
    expect(normalizeEncoderOptionKey('---')).toBe('')
    expect(isReservedEncoderOption('---')).toBe(true)
    expect(parseEncoderOptions('---=1')).toBeNull()
    expect(parseEncoderOptions('-=value')).toBeNull()
  })

  it('rejects duplicate normalized keys across leading dashes and case', () => {
    expect(parseEncoderOptions('-crf=22\ncrf=23')).toBeNull()
    expect(parseEncoderOptions('--preset=fast\nPRESET=slow')).toBeNull()
    expect(parseEncoderOptions('crf=22\ncrf=23')).toBeNull()
  })

  it('rejects reserved FFmpeg control, stream, codec, and file I/O flags', () => {
    const reserved = [
      'i=/etc/passwd',
      '-i=/etc/passwd',
      'input=/a.mp4',
      'y=1',
      'n=1',
      'f=mp4',
      'map=0:v',
      'map_metadata=-1',
      'vf=scale=100:100',
      'af=volume=2',
      'filter:v=scale=100:100',
      'filter_complex=concat',
      'filter_complex_script=/tmp/x',
      'filter_script:v=/tmp/x',
      'c:v=libx264',
      'codec:a=aac',
      'vcodec=copy',
      'acodec=copy',
      'vn=1',
      'an=1',
      'progress=pipe:1',
      'hwaccel=cuda',
      'init_hw_device=vaapi',
      'vstats=1',
      'vstats_file=/tmp/vstats',
      'passlogfile=/tmp/pass',
      'sdp_file=/tmp/sdp',
      'dump_attachment:t=/tmp/a',
      'attach=/tmp/a',
      'pre=/tmp/p',
      'fpre=/tmp/p',
      'vpre=/tmp/p',
      'apre=/tmp/p',
      'spre=/tmp/p',
      'report=1',
      'loglevel=quiet',
      'stats_enc_pre=/tmp/s1',
      'stats_enc_post=/tmp/s2',
      'stats_mux_pre=/tmp/s3',
      'stats_enc_pre_fmt=x',
      'stats_enc_post_fmt=x',
      'stats_mux_pre_fmt=x',
      'output=/tmp/out.mp4',
      'protocol_whitelist=file,http',
    ]
    for (const entry of reserved) {
      expect(parseEncoderOptions(entry), `expected ${entry} to be rejected`).toBeNull()
    }
  })

  it('rejects NUL bytes and malformed lines', () => {
    expect(parseEncoderOptions('crf=22\0')).toBeNull()
    expect(parseEncoderOptions('=value')).toBeNull()
    expect(parseEncoderOptions('crf=')).toBeNull()
    expect(parseEncoderOptions('not-an-option')).toBeNull()
  })
})
