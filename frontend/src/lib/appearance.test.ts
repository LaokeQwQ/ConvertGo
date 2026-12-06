import { describe, expect, it, vi } from 'vitest'
import { accentForeground, applyAppearance, contrast, defaultFontStack, defaults, resolvedTheme, settingsError, themeTokens, validAccent, validMirror } from './appearance'
import { catalogs, resolveLocale, translator } from './i18n'
import { compareVersions } from './versions'

describe('locale selection and catalogs', () => {
  it('matches English and Chinese subtags cleanly and defaults to Simplified Chinese', () => {
    expect(resolveLocale(['en-US'])).toBe('en-US')
    expect(resolveLocale(['en-GB'])).toBe('en-US')
    expect(resolveLocale(['en-AU'])).toBe('en-US')
    expect(resolveLocale(['en'])).toBe('en-US')
    expect(resolveLocale(['en_CA'])).toBe('en-US')
    expect(resolveLocale(['zh-CN'])).toBe('zh-CN')
    expect(resolveLocale(['zh-TW'])).toBe('zh-CN')
    expect(resolveLocale(['zh'])).toBe('zh-CN')
    expect(resolveLocale(['fr-FR', 'en-GB'])).toBe('en-US')
    expect(resolveLocale(['de-DE'])).toBe('zh-CN')
    expect(resolveLocale([])).toBe('zh-CN')
  })
  it('ships matching catalogs and interpolates actual values', () => {
    expect(Object.keys(catalogs['en-US']).sort()).toEqual(Object.keys(catalogs['zh-CN']).sort())
    expect(translator('en-US')('fileCount', { count: 2 })).toBe('2 input(s)')
    expect(translator('zh-CN')('queue')).toBe('队列')
    for (const catalog of Object.values(catalogs)) for (const message of Object.values(catalog)) expect(message.trim().length).toBeGreaterThan(0)
  })
})

describe('appearance preferences', () => {
  it('resolves system and explicit themes', () => {
    expect(resolvedTheme('system', true)).toBe('dark')
    expect(resolvedTheme('system', false)).toBe('light')
    expect(resolvedTheme('light', true)).toBe('light')
    expect(resolvedTheme('dark', false)).toBe('dark')
  })
  it('preserves exact approved palette values and readable accent contrast against track, canvas, and foreground', () => {
    expect(themeTokens.light.canvas).toBe('#F5F3ED')
    expect(themeTokens.dark.canvas).toBe('#1F2521')
    for (const [theme, palette] of Object.entries(themeTokens) as Array<['light' | 'dark', (typeof themeTokens)['light'] | (typeof themeTokens)['dark']]>) {
      expect(contrast(palette.ink, palette.canvas)).toBeGreaterThanOrEqual(4.5)
      expect(contrast(palette.muted, palette.surface)).toBeGreaterThanOrEqual(4.5)
      expect(contrast(palette.accent, accentForeground(palette.accent))).toBeGreaterThanOrEqual(4.5)
      expect(contrast(palette.accent, palette.rule)).toBeGreaterThanOrEqual(3.0)
      expect(contrast(palette.accent, palette.canvas)).toBeGreaterThanOrEqual(3.0)
      expect(validAccent(palette.accent, theme)).toBe(true)
    }
  })
  it('applies a local font with CJK fallbacks, validates accent for the active theme, and syncs Wails window theme', () => {
    const rt = (window as unknown as { runtime: { WindowSetBackgroundColour: (...a: number[]) => void; WindowSetDarkTheme: () => void } }).runtime
    const setBg = vi.spyOn(rt, 'WindowSetBackgroundColour')
    const setDark = vi.spyOn(rt, 'WindowSetDarkTheme')

    const darkSettings = { ...defaults(['en-US']), theme: 'dark' as const, font_family: 'Local Font', accent_hex: '#5BA4E6' }
    applyAppearance(darkSettings, ['Local Font'], false)
    expect(document.documentElement.dataset.theme).toBe('dark')
    expect(document.documentElement.lang).toBe('en-US')
    expect(document.documentElement.style.getPropertyValue('--ui-font')).toContain('Local Font')
    expect(document.documentElement.style.getPropertyValue('--ui-font')).toContain('PingFang SC')
    expect(document.documentElement.style.getPropertyValue('--accent')).toBe('#5BA4E6')
    expect(setBg).toHaveBeenCalledWith(31, 37, 33, 255)
    expect(setDark).toHaveBeenCalledOnce()

    // Invisible dark accent falls back to theme default
    applyAppearance({ ...darkSettings, accent_hex: '#123456' }, [], false)
    expect(document.documentElement.style.getPropertyValue('--accent')).toBe(themeTokens.dark.accent)
    expect(document.documentElement.style.getPropertyValue('--ui-font')).toBe(defaultFontStack)

    // Same dark accent is high-contrast and valid on light theme
    applyAppearance({ ...darkSettings, theme: 'light', accent_hex: '#123456' }, [], false)
    expect(document.documentElement.style.getPropertyValue('--accent')).toBe('#123456')
  })
  it('rejects invisible accents, trailing ?/# mirror URLs, concurrency bounds, and non-local engine overrides', () => {
    expect(validAccent('red')).toBe(false)
    expect(validAccent('#fff')).toBe(false)
    expect(validAccent('')).toBe(true)
    expect(validAccent('#D5D9D2', 'light')).toBe(false)
    expect(validAccent('#FFFFFF', 'light')).toBe(false)
    expect(validAccent('#46504A', 'dark')).toBe(false)
    expect(validAccent('#123456', 'dark')).toBe(false)
    expect(validAccent('#123456', 'light')).toBe(true)

    expect(validMirror('https://mirror.test')).toBe(true)
    expect(validMirror('https://mirror.test?')).toBe(false)
    expect(validMirror('https://mirror.test#')).toBe(false)
    expect(validMirror('https://mirror.test?a=1')).toBe(false)
    expect(validMirror('https://mirror.test#frag')).toBe(false)

    expect(settingsError({ ...defaults(), max_concurrent_jobs: 1.5 })).toBe('invalidConcurrency')
    expect(settingsError({ ...defaults(), max_concurrent_jobs: 5 }, false, 4)).toBe('invalidConcurrency')
    expect(settingsError({ ...defaults(), update_source: 'mirror', update_mirror_url: 'http://mirror.test' })).toBe('invalidMirror')
    expect(settingsError({ ...defaults(), update_source: 'mirror', update_mirror_url: 'https://user:pass@mirror.test' })).toBe('invalidMirror')
    expect(settingsError({ ...defaults(), update_source: 'mirror', update_mirror_url: 'https://mirror.test#' })).toBe('invalidMirror')
    expect(settingsError({ ...defaults(), ffmpeg_path: 'https://example.test/ffmpeg' })).toBe('invalidFFmpegPath')
  })
})

describe('current and latest release comparison', () => {
  it('does not offer equal or older versions as updates', () => {
    expect(compareVersions('v1.2.0', '1.2.0')).toBe(0)
    expect(compareVersions('1.1.9', '1.2.0')).toBe(-1)
    expect(compareVersions('1.10.0', '1.2.0')).toBe(1)
    expect(compareVersions('1.2.0', '1.2.0-rc.1')).toBe(1)
    expect(compareVersions('1.2.0-rc.2', '1.2.0-rc.10')).toBe(-1)
    expect(compareVersions('1.0.0', 'dev')).toBeNull()
  })
})
