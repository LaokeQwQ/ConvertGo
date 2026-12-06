import { describe, expect, it } from 'vitest'
import { catalogs, translator } from './i18n'
import type { MessageKey } from './i18n'

function placeholders(text: string): string[] {
  return [...text.matchAll(/\{(\w+)\}/g)].map(match => match[1]).sort()
}

describe('bilingual i18n catalogs', () => {
  it('keeps en-US and zh-CN keys and interpolation placeholders in sync', () => {
    const enKeys = Object.keys(catalogs['en-US']).sort() as MessageKey[]
    const zhKeys = Object.keys(catalogs['zh-CN']).sort() as MessageKey[]
    expect(zhKeys).toEqual(enKeys)

    for (const key of enKeys) {
      expect(catalogs['en-US'][key].trim().length, `en-US.${key}`).toBeGreaterThan(0)
      expect(catalogs['zh-CN'][key].trim().length, `zh-CN.${key}`).toBeGreaterThan(0)
      expect(placeholders(catalogs['zh-CN'][key]), `placeholders for ${key}`).toEqual(
        placeholders(catalogs['en-US'][key]),
      )
    }
  })

  it('uses clean punctuation on trim labels and interpolates Round 2 messages', () => {
    const tEn = translator('en-US')
    const tZh = translator('zh-CN')
    expect(tEn('start')).toBe('Start time (s)')
    expect(tEn('end')).toBe('End time (s, 0 for end)')
    expect(tZh('start')).toBe('起始时间（秒）')
    expect(tZh('end')).toBe('结束时间（秒，0 表示结尾）')
    expect(tEn('retriedFailedToast', { count: 3 })).toBe('Re-queued 3 failed job(s).')
    expect(tZh('retriedFailedToast', { count: 3 })).toBe('已重新加入 3 个失败任务。')
    expect(tEn('switchToHardware', { encoder: 'h264_nvenc' })).toContain('h264_nvenc')
    expect(tZh('switchToSoftware', { encoder: 'libx264' })).toContain('libx264')
  })
})
