import { resolveLocale } from './i18n'
import { isLocalPath } from './queue'
import type { Settings, Theme } from './types'

export const themeTokens = {
  light: { canvas: '#F5F3ED', surface: '#FFFFFF', ink: '#242A26', muted: '#56605A', rule: '#D5D9D2', accent: '#A94F31' },
  dark: { canvas: '#1F2521', surface: '#2A322D', ink: '#EEF1EA', muted: '#B7C0B8', rule: '#46504A', accent: '#E89A74' },
} as const

export const defaultFontStack = 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei UI", "Noto Sans CJK SC", sans-serif'

export function defaults(languages: readonly string[] = []): Settings {
  return {
    locale: resolveLocale(languages), theme: 'system', accent_hex: '', font_family: '', ffmpeg_path: '',
    max_concurrent_jobs: 1, prevent_sleep: false, update_source: 'github',
    update_mirror_url: '', auto_check_updates: false,
  }
}

export function resolvedTheme(theme: Theme, systemDark: boolean): 'light' | 'dark' {
  return theme === 'system' ? (systemDark ? 'dark' : 'light') : theme
}

function luminance(hex: string): number {
  const values = [1, 3, 5].map(offset => {
    const value = parseInt(hex.slice(offset, offset + 2), 16) / 255
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  })
  return values[0] * 0.2126 + values[1] * 0.7152 + values[2] * 0.0722
}

export function contrast(first: string, second: string): number {
  const a = luminance(first)
  const b = luminance(second)
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
}

export function accentForeground(hex: string): string {
  return contrast(hex, '#FFFFFF') >= contrast(hex, '#242A26') ? '#FFFFFF' : '#242A26'
}

export function validAccent(hex: string, theme?: 'light' | 'dark'): boolean {
  const value = hex.trim()
  if (value === '') return true
  if (!/^#[\da-f]{6}$/i.test(value)) return false
  if (contrast(value, accentForeground(value)) < 4.5) return false
  if (theme) {
    const tokens = themeTokens[theme]
    if (contrast(value, tokens.rule) < 3.0 || contrast(value, tokens.canvas) < 3.0) return false
  }
  return true
}

export function validMirror(value: string): boolean {
  const trimmed = value.trim()
  if (!trimmed || trimmed.includes('?') || trimmed.includes('#')) return false
  try {
    const url = new URL(trimmed)
    return url.protocol === 'https:' && !url.username && !url.password && !url.search && !url.hash
  } catch {
    return false
  }
}

export function settingsError(
  settings: Settings,
  systemDark = false,
  maxConcurrency: number | null = null,
): 'invalidAccent' | 'invalidConcurrency' | 'invalidMirror' | 'invalidFFmpegPath' | null {
  const theme = resolvedTheme(settings.theme, systemDark)
  if (!validAccent(settings.accent_hex.trim(), theme)) return 'invalidAccent'
  if (!Number.isInteger(settings.max_concurrent_jobs) || settings.max_concurrent_jobs < 1 || (maxConcurrency !== null && settings.max_concurrent_jobs > maxConcurrency)) {
    return 'invalidConcurrency'
  }
  if (settings.update_source === 'mirror' && !validMirror(settings.update_mirror_url)) return 'invalidMirror'
  const ffmpeg = settings.ffmpeg_path.trim()
  if (ffmpeg && !isLocalPath(ffmpeg)) return 'invalidFFmpegPath'
  return null
}

let lastWindowThemeKey = ''

function syncWailsWindowTheme(settingTheme: Theme, effectiveTheme: 'light' | 'dark'): void {
  if (typeof window === 'undefined') return
  const key = `${settingTheme}:${effectiveTheme}`
  if (key === lastWindowThemeKey) return
  const runtime = (window as unknown as { runtime?: Record<string, unknown> }).runtime
  if (!runtime) return
  lastWindowThemeKey = key
  if (typeof runtime.WindowSetBackgroundColour === 'function') {
    const setBg = runtime.WindowSetBackgroundColour as (r: number, g: number, b: number, a: number) => void
    if (effectiveTheme === 'dark') setBg(31, 37, 33, 255)
    else setBg(245, 243, 237, 255)
  }
  if (settingTheme === 'system' && typeof runtime.WindowSetSystemDefaultTheme === 'function') {
    ;(runtime.WindowSetSystemDefaultTheme as () => void)()
  } else if (effectiveTheme === 'dark' && typeof runtime.WindowSetDarkTheme === 'function') {
    ;(runtime.WindowSetDarkTheme as () => void)()
  } else if (effectiveTheme === 'light' && typeof runtime.WindowSetLightTheme === 'function') {
    ;(runtime.WindowSetLightTheme as () => void)()
  }
}

export function applyAppearance(settings: Settings, fonts: readonly string[], systemDark: boolean): void {
  const root = document.documentElement
  const theme = resolvedTheme(settings.theme, systemDark)
  if (root.dataset.theme !== theme) root.dataset.theme = theme
  if (root.lang !== settings.locale) root.lang = settings.locale
  if (root.style.colorScheme !== theme) root.style.colorScheme = theme

  const trimmedAccent = settings.accent_hex.trim()
  const accent = trimmedAccent && validAccent(trimmedAccent, theme) ? trimmedAccent : themeTokens[theme].accent
  const accentInk = accentForeground(accent)
  if (root.style.getPropertyValue('--accent') !== accent) root.style.setProperty('--accent', accent)
  if (root.style.getPropertyValue('--accent-ink') !== accentInk) root.style.setProperty('--accent-ink', accentInk)

  const family = fonts.includes(settings.font_family) ? settings.font_family : ''
  const fontStack = family ? `${JSON.stringify(family)}, ${defaultFontStack}` : defaultFontStack
  if (root.style.getPropertyValue('--ui-font') !== fontStack) root.style.setProperty('--ui-font', fontStack)

  syncWailsWindowTheme(settings.theme, theme)
}

export function setWindowTitle(title: string): void {
  if (typeof document !== 'undefined') document.title = title
  if (typeof window === 'undefined') return
  const runtime = (window as unknown as { runtime?: Record<string, unknown> }).runtime
  if (typeof runtime?.WindowSetTitle === 'function') {
    ;(runtime.WindowSetTitle as (value: string) => void)(title)
  }
}
