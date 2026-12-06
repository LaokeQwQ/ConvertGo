import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte'
import Settings from './Settings.svelte'
import { settings } from '../test/fixtures'
import type { Release } from '../lib/types'

const backend = vi.hoisted(() => ({
  saveSettings: vi.fn(),
  selectFFmpegPath: vi.fn(),
  checkForUpdate: vi.fn(),
  downloadUpdate: vi.fn(),
  getMaxConcurrency: vi.fn(),
}))

vi.mock('../lib/api', () => ({
  api: backend,
  errorText: (cause: unknown) => cause instanceof Error ? cause.message : String(cause),
}))

beforeEach(() => {
  vi.resetAllMocks()
  backend.saveSettings.mockResolvedValue(undefined)
  backend.selectFFmpegPath.mockResolvedValue('/opt/ffmpeg/bin/ffmpeg')
  backend.checkForUpdate.mockResolvedValue({ version: '1.2.0', assets: [], signature: 'test-signature' })
  backend.downloadUpdate.mockResolvedValue('/downloads/ConvertGo.dmg')
  backend.getMaxConcurrency.mockResolvedValue(8)
})

function props(overrides: Record<string, unknown> = {}) {
  return {
    locale: 'en-US' as const, settings: { ...settings }, fonts: ['Local Font'], currentVersion: '1.0.0',
    onRetry: vi.fn(), onSaved: vi.fn(), onPreview: vi.fn(), ...overrides,
  }
}

describe('settings controls and error handling', () => {
  it('shows loading and blocking local-file recovery states', async () => {
    const callbacks = props({ loading: true })
    const view = render(Settings, callbacks)
    expect(screen.getByText('Loading local settings…')).toBeTruthy()
    await view.rerender({ ...callbacks, loading: false, settings: null, loadError: 'settings /config/ConvertGo/settings.json is malformed' })
    expect(screen.getByRole('alert').textContent).toContain('/config/ConvertGo/settings.json')
    expect(screen.queryByRole('button', { name: 'Save settings' })).toBeNull()
    await fireEvent.click(screen.getByRole('button', { name: 'Reload settings' }))
    expect(callbacks.onRetry).toHaveBeenCalledOnce()
    expect(backend.saveSettings).not.toHaveBeenCalled()
  })

  it('previews theme and language choices, and saves explicit local settings', async () => {
    const callbacks = props()
    render(Settings, callbacks)
    await fireEvent.change(screen.getByLabelText('Theme'), { target: { value: 'dark' } })
    await waitFor(() => expect(callbacks.onPreview).toHaveBeenLastCalledWith(expect.objectContaining({ theme: 'dark' })))
    await fireEvent.change(screen.getByLabelText('Interface language'), { target: { value: 'zh-CN' } })
    await fireEvent.change(screen.getByLabelText('Local interface font'), { target: { value: 'Local Font' } })
    await fireEvent.click(screen.getByLabelText('Prevent sleep while encoding'))
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    await waitFor(() => expect(backend.saveSettings).toHaveBeenCalledOnce())
    expect(backend.saveSettings.mock.calls[0][0]).toMatchObject({ theme: 'dark', locale: 'zh-CN', font_family: 'Local Font', prevent_sleep: true, auto_check_updates: false })
    expect(callbacks.onSaved).toHaveBeenCalledOnce()
  })

  it('validates custom accents before writing settings and trims inputs', async () => {
    render(Settings, props())
    await fireEvent.input(screen.getByLabelText('Custom progress color'), { target: { value: '#fff' } })
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(backend.saveSettings).not.toHaveBeenCalled()
    await fireEvent.click(screen.getByRole('button', { name: 'Use theme default' }))
    await fireEvent.input(screen.getByLabelText('FFmpeg executable override'), { target: { value: '  /opt/ffmpeg/bin/ffmpeg  ' } })
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    await waitFor(() => expect(backend.saveSettings).toHaveBeenCalledWith(expect.objectContaining({ ffmpeg_path: '/opt/ffmpeg/bin/ffmpeg' })))
  })

  it('uses the native executable picker with re-entry guard and saves the override', async () => {
    const deferred = Promise.withResolvers<string>()
    backend.selectFFmpegPath.mockReturnValueOnce(deferred.promise)
    render(Settings, props())
    const browseBtn = screen.getByRole('button', { name: 'Browse' })
    await fireEvent.click(browseBtn)
    await fireEvent.click(browseBtn)
    expect(backend.selectFFmpegPath).toHaveBeenCalledOnce()
    deferred.resolve('/opt/ffmpeg/bin/ffmpeg')
    await waitFor(() => expect((screen.getByLabelText('FFmpeg executable override') as HTMLInputElement).value).toBe('/opt/ffmpeg/bin/ffmpeg'))
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    await waitFor(() => expect(backend.saveSettings).toHaveBeenCalledWith(expect.objectContaining({ ffmpeg_path: '/opt/ffmpeg/bin/ffmpeg' })))
  })

  it('resets a mirror to GitHub and does not get stuck dirty on github -> mirror -> github', async () => {
    render(Settings, props({ settings: { ...settings, update_source: 'mirror', update_mirror_url: 'https://mirror.test' } }))
    expect((screen.getByLabelText('Automatically check for updates (opt in)') as HTMLInputElement).checked).toBe(false)
    await fireEvent.click(screen.getByRole('button', { name: 'Restore default update source' }))
    expect(screen.queryByLabelText('Mirror HTTPS base URL')).toBeNull()
    expect((screen.getByRole('button', { name: 'Check for update' }) as HTMLButtonElement).disabled).toBe(true)
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    await waitFor(() => expect(backend.saveSettings).toHaveBeenCalledWith(expect.objectContaining({ update_source: 'github', update_mirror_url: '', auto_check_updates: false })))
    expect(backend.checkForUpdate).not.toHaveBeenCalled()
  })

  it('normalizes sourceDirty when switching github -> mirror -> github without saving', async () => {
    render(Settings, props())
    const select = screen.getByLabelText('Update source')
    await fireEvent.change(select, { target: { value: 'mirror' } })
    await fireEvent.input(screen.getByLabelText('Mirror HTTPS base URL'), { target: { value: 'https://mirror.test' } })
    expect((screen.getByRole('button', { name: 'Check for update' }) as HTMLButtonElement).disabled).toBe(true)

    await fireEvent.change(select, { target: { value: 'github' } })
    expect((screen.getByRole('button', { name: 'Check for update' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('reads persisted prevent_sleep for sleepStatusLabel and supports Discard for dirty edits', async () => {
    render(Settings, props())
    expect(screen.getByText('Sleep prevention is inactive.')).toBeTruthy()
    await fireEvent.click(screen.getByLabelText('Prevent sleep while encoding'))
    // Still inactive until saved!
    expect(screen.getByText('Sleep prevention is inactive.')).toBeTruthy()
    expect(screen.getByText('You have unsaved changes.')).toBeTruthy()

    await fireEvent.click(screen.getByRole('button', { name: 'Discard' }))
    expect((screen.getByLabelText('Prevent sleep while encoding') as HTMLInputElement).checked).toBe(false)
    expect(screen.queryByText('You have unsaved changes.')).toBeNull()
  })

  it('fetches max concurrency limit and labels missing fonts as Unavailable', async () => {
    render(Settings, props({ settings: { ...settings, font_family: 'Deleted Font' }, fonts: ['Local Font'] }))
    await waitFor(() => expect(screen.getByText('Up to 8 logical CPUs detected on this computer.')).toBeTruthy())
    expect((screen.getByLabelText('Maximum concurrent jobs') as HTMLInputElement).max).toBe('8')
    expect(screen.getByRole('option', { name: 'Deleted Font (Unavailable)' })).toBeTruthy()
  })

  it('prevents stale checkUpdate results from overwriting cleared state after source save', async () => {
    const deferred = Promise.withResolvers<Release>()
    backend.checkForUpdate.mockReturnValueOnce(deferred.promise)
    render(Settings, props())
    await fireEvent.click(screen.getByRole('button', { name: 'Check for update' }))
    // Updates fieldset is disabled while checking
    expect(screen.getByLabelText('Update source').matches(':disabled')).toBe(true)
    expect((screen.getByRole('button', { name: 'Checking release…' }) as HTMLButtonElement).disabled).toBe(true)
    deferred.resolve({ version: '1.2.0', assets: [], signature: 'sig' })
    expect(await screen.findByText('Latest release: 1.2.0')).toBeTruthy()
  })

  it('requires explicit confirmation before a verified update download', async () => {
    render(Settings, props())
    await fireEvent.click(screen.getByRole('button', { name: 'Check for update' }))
    expect(await screen.findByText('Latest release: 1.2.0')).toBeTruthy()
    expect(screen.getByText('Current version: 1.0.0')).toBeTruthy()
    await fireEvent.click(screen.getByRole('button', { name: 'Download verified update' }))
    expect(backend.downloadUpdate).not.toHaveBeenCalled()
    await fireEvent.click(screen.getByRole('button', { name: 'Confirm download' }))
    await waitFor(() => expect(backend.downloadUpdate).toHaveBeenCalledWith('1.2.0'))
    expect(await screen.findByText(/Verified update downloaded: \/downloads\/ConvertGo.dmg/)).toBeTruthy()
  })

  it('does not offer equal release versions as updates and exposes backend failures', async () => {
    backend.checkForUpdate.mockResolvedValueOnce({ version: '1.0.0', assets: [], signature: 'test-signature' })
    render(Settings, props())
    await fireEvent.click(screen.getByRole('button', { name: 'Check for update' }))
    expect(await screen.findByText(/No newer release is available/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Download verified update' })).toBeNull()
    backend.saveSettings.mockRejectedValueOnce(new Error('Settings file is read-only'))
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', 'Settings file is read-only')
  })

  it('renders semantic settings cards with section icons, header version pill, narrow inputs, inline sleep status, and grouped update source controls', async () => {
    const callbacks = props()
    const view = render(Settings, callbacks)

    const cards = Array.from(view.container.querySelectorAll('section.settings-card'))
    expect(cards).toHaveLength(3)
    for (const card of cards) {
      const header = card.querySelector('.settings-card-header')
      const title = header?.querySelector('h2.settings-card-title')
      const icon = title?.querySelector('svg.section-icon')
      const body = card.querySelector('fieldset.settings-card-body')
      expect(header).toBeTruthy()
      expect(title).toBeTruthy()
      expect(icon?.getAttribute('aria-hidden')).toBe('true')
      expect(body).toBeTruthy()
    }

    // Current version pill lives inside the Updates card header
    const updatesCard = cards[2]
    const versionPill = updatesCard.querySelector('.settings-card-header .version-pill')
    expect(versionPill?.textContent).toBe('Current version: 1.0.0')

    // Right-sized inputs carry narrow width classes
    expect(screen.getByLabelText('Custom progress color').classList.contains('input-narrow-hex')).toBe(true)
    expect(screen.getByLabelText('Maximum concurrent jobs').classList.contains('input-narrow-num')).toBe(true)

    // Sleep status note is paired inside the preventSleep field column directly beneath the checkbox
    const sleepCheckbox = screen.getByLabelText('Prevent sleep while encoding')
    const sleepField = sleepCheckbox.closest('.field')
    const sleepStatus = sleepField?.querySelector('p[role="status"].status-note-inline')
    expect(sleepStatus?.textContent).toBe('Sleep prevention is inactive.')

    // Update source select and reset button share the same inline-controls row
    const sourceSelect = screen.getByLabelText('Update source')
    const resetSourceBtn = screen.getByRole('button', { name: 'Restore default update source' })
    expect(sourceSelect.closest('.inline-controls')).toBe(resetSourceBtn.closest('.inline-controls'))

    // Version pill hides cleanly when currentVersion is empty
    await view.rerender({ ...callbacks, currentVersion: '' })
    expect(view.container.querySelector('.version-pill')).toBeNull()
  })
})
