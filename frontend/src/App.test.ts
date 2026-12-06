import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte'
import App from './App.svelte'
import { capabilities, job, media, profile, settings } from './test/fixtures'
import type { SleepInhibitionStatus } from './lib/types'

const backend = vi.hoisted(() => ({
  getSettings: vi.fn(),
  listFonts: vi.fn(),
  getCurrentVersion: vi.fn(),
  getSleepInhibitionStatus: vi.fn(),
  checkForUpdate: vi.fn(),
  saveSettings: vi.fn(),
  getJobs: vi.fn(),
  getQueueStatus: vi.fn(),
  pauseQueue: vi.fn(),
  retryFailedJobs: vi.fn(),
  listProfiles: vi.fn(),
  getCapabilities: vi.fn(),
  probeFile: vi.fn(),
  getMaxConcurrency: vi.fn(),
  onFiles: null as ((paths: string[]) => void) | null,
}))

vi.mock('./lib/api', () => ({
  api: backend,
  errorText: (cause: unknown) => cause instanceof Error ? cause.message : String(cause),
  subscribeJobs: () => vi.fn(),
  subscribeQueueStatus: () => vi.fn(),
  subscribeFiles: (cb: (paths: string[]) => void) => {
    backend.onFiles = cb
    return vi.fn()
  },
}))

beforeEach(() => {
  vi.resetAllMocks()
  backend.onFiles = null
  backend.getSettings.mockResolvedValue({ ...settings })
  backend.getSleepInhibitionStatus.mockResolvedValue({ active: false, error: '' })
  backend.listFonts.mockResolvedValue([])
  backend.getCurrentVersion.mockResolvedValue('1.0.0')
  backend.getJobs.mockResolvedValue([])
  backend.getQueueStatus.mockResolvedValue({ started: false, paused: false })
  backend.pauseQueue.mockResolvedValue(undefined)
  backend.retryFailedJobs.mockResolvedValue(0)
  backend.listProfiles.mockResolvedValue([profile])
  backend.getCapabilities.mockResolvedValue(capabilities)
  backend.saveSettings.mockResolvedValue(undefined)
  backend.checkForUpdate.mockResolvedValue({ version: '1.1.0', assets: [], signature: 'test-signature' })
  backend.probeFile.mockResolvedValue(media)
  backend.getMaxConcurrency.mockResolvedValue(4)
})

describe('application preference lifecycle', () => {
  it('does not check updates at startup without a persisted opt-in', async () => {
    render(App)
    await screen.findByText('No files in the queue')
    expect(backend.checkForUpdate).not.toHaveBeenCalled()
    expect(document.documentElement.lang).toBe('en-US')
  })

  it('checks only when opted in, never downloads automatically, and does not re-check on unrelated settings saves', async () => {
    backend.getSettings.mockResolvedValue({ ...settings, auto_check_updates: true })
    render(App)
    await waitFor(() => expect(backend.checkForUpdate).toHaveBeenCalledOnce())
    await fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    expect(await screen.findByText('Latest release: 1.1.0')).toBeTruthy()
    expect(screen.queryByText('Downloading and verifying…')).toBeNull()

    // Saving theme change must NOT re-trigger checkForUpdate
    await fireEvent.change(screen.getByLabelText('Theme'), { target: { value: 'dark' } })
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    await waitFor(() => expect(backend.saveSettings).toHaveBeenCalledOnce())
    expect(backend.checkForUpdate).toHaveBeenCalledOnce()
  })

  it('previews light and dark themes, then restores unsaved appearance on leaving Settings', async () => {
    render(App)
    await screen.findByText('No files in the queue')
    await fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    await fireEvent.change(screen.getByLabelText('Theme'), { target: { value: 'dark' } })
    await waitFor(() => expect(document.documentElement.dataset.theme).toBe('dark'))
    await fireEvent.click(screen.getByRole('button', { name: 'Queue' }))
    await waitFor(() => expect(document.documentElement.dataset.theme).toBe('light'))
  })

  it('blocks queue writes on malformed settings and refreshes queue profiles on recovery', async () => {
    backend.getSettings.mockRejectedValueOnce(new Error('settings /config/ConvertGo/settings.json is malformed'))
    backend.getJobs.mockResolvedValue([job()])
    render(App)
    const start = await screen.findByRole('button', { name: /开始队列|Start queue/ })
    expect((start as HTMLButtonElement).disabled).toBe(true)
    await fireEvent.click(screen.getAllByRole('button', { name: /设置|Settings/ })[0])
    expect(await screen.findByText('settings /config/ConvertGo/settings.json is malformed')).toBeTruthy()
    expect(screen.queryByRole('button', { name: /保存设置|Save settings/ })).toBeNull()

    const callsBefore = backend.listProfiles.mock.calls.length
    backend.getSettings.mockResolvedValueOnce({ ...settings })
    await fireEvent.click(screen.getByRole('button', { name: /重新读取设置|Reload settings/ }))
    await waitFor(() => expect(backend.listProfiles.mock.calls.length).toBeGreaterThan(callsBefore))
  })

  it('switches to Queue automatically when files are dropped while on Settings', async () => {
    render(App)
    await screen.findByText('No files in the queue')
    await fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    expect(await screen.findByRole('heading', { name: 'Settings' })).toBeTruthy()

    backend.onFiles?.([media.path])
    expect(await screen.findByLabelText('Output file')).toBeTruthy()
    expect(screen.queryByRole('heading', { name: 'Settings' })).toBeNull()
  })

  it('guards sleep:status event against stale initial getSleepInhibitionStatus response', async () => {
    const deferred = Promise.withResolvers<SleepInhibitionStatus>()
    backend.getSleepInhibitionStatus.mockReturnValueOnce(deferred.promise)
    const holder: { cb: ((status: SleepInhibitionStatus) => void) | null } = { cb: null }
    const runtime = (window as unknown as { runtime: { EventsOnMultiple: (name: string, cb: (status: SleepInhibitionStatus) => void) => () => void } }).runtime
    vi.spyOn(runtime, 'EventsOnMultiple').mockImplementation((name, cb) => {
      if (name === 'sleep:status') holder.cb = cb
      return () => {}
    })

    render(App)
    await screen.findByText('No files in the queue')
    holder.cb?.({ active: true, error: '' })
    deferred.resolve({ active: false, error: '' })

    await fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    expect(await screen.findByText('Sleep prevention is active while encoding.')).toBeTruthy()
  })

  it('syncs window title with active job progress', async () => {
    const runtime = (window as unknown as { runtime: { WindowSetTitle: (title: string) => void } }).runtime
    const titleSpy = vi.spyOn(runtime, 'WindowSetTitle')
    backend.getJobs.mockResolvedValue([job('running')])
    render(App)
    await waitFor(() => expect(titleSpy).toHaveBeenCalledWith('ConvertGo — 25% (1)'))
  })

  it('registers Wails OnFileDrop on mount, ignores non-file drags, and clears overlay on file drop', async () => {
    const runtime = (window as unknown as { runtime: { OnFileDrop: (...args: unknown[]) => void; OnFileDropOff: () => void } }).runtime
    const onFileDropSpy = vi.spyOn(runtime, 'OnFileDrop')
    const onFileDropOffSpy = vi.spyOn(runtime, 'OnFileDropOff')

    const { container, unmount } = render(App)
    await screen.findByText('No files in the queue')
    expect(onFileDropSpy).toHaveBeenCalledWith(expect.any(Function), true)

    const shell = container.querySelector('.application-shell')!
    // Text-only drag inside the app must NOT activate the file drop overlay
    const textDrag = new Event('dragenter', { cancelable: true }) as DragEvent
    Object.defineProperty(textDrag, 'dataTransfer', { value: { types: ['text/plain'] } })
    window.dispatchEvent(textDrag)
    expect(shell.classList.contains('dragging-over')).toBe(false)

    // File drag activates overlay, and files:dropped clears it even if DOM drop doesn't fire
    const fileDrag = new Event('dragenter', { cancelable: true }) as DragEvent
    Object.defineProperty(fileDrag, 'dataTransfer', { value: { types: ['Files'] } })
    window.dispatchEvent(fileDrag)
    await waitFor(() => expect(shell.classList.contains('dragging-over')).toBe(true))

    backend.onFiles?.([media.path])
    await waitFor(() => expect(shell.classList.contains('dragging-over')).toBe(false))

    unmount()
    expect(onFileDropOffSpy).toHaveBeenCalledOnce()
  })

  it('persists settings and refreshes Queue capabilities even when switching tabs mid-save', async () => {
    const deferred = Promise.withResolvers<void>()
    backend.saveSettings.mockReturnValueOnce(deferred.promise)

    render(App)
    await screen.findByText('No files in the queue')
    const profileCallsBefore = backend.listProfiles.mock.calls.length

    await fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
    await fireEvent.change(screen.getByLabelText('Theme'), { target: { value: 'dark' } })
    await fireEvent.input(screen.getByLabelText('FFmpeg executable override'), { target: { value: '/opt/ffmpeg/bin/ffmpeg' } })
    await fireEvent.click(screen.getByRole('button', { name: 'Save settings' }))
    await waitFor(() => expect(backend.saveSettings).toHaveBeenCalledOnce())

    // User switches back to Queue before SaveSettings resolves
    await fireEvent.click(screen.getByRole('button', { name: 'Queue' }))
    await waitFor(() => expect(document.documentElement.dataset.theme).toBe('light'))

    // SaveSettings now resolves on backend -> App must apply saved dark theme & refresh profiles!
    deferred.resolve()
    await waitFor(() => expect(document.documentElement.dataset.theme).toBe('dark'))
    await waitFor(() => expect(backend.listProfiles.mock.calls.length).toBeGreaterThan(profileCallsBefore))
  })

  it('tracks window scroll passively for app-bar elevation and cleans up on unmount', async () => {
    const addSpy = vi.spyOn(window, 'addEventListener')
    const removeSpy = vi.spyOn(window, 'removeEventListener')
    Object.defineProperty(window, 'scrollY', { configurable: true, writable: true, value: 0 })

    try {
      const { container, unmount } = render(App)
      await screen.findByText('No files in the queue')

      const header = container.querySelector('header.app-bar')!
      const inner = header.querySelector('.app-bar-inner')!
      expect(inner.querySelector('.wordmark')).toBeTruthy()
      expect(inner.querySelector('nav')).toBeTruthy()
      expect(header.classList.contains('app-bar-scrolled')).toBe(false)

      const scrollRegistration = addSpy.mock.calls.find(call => call[0] === 'scroll')
      expect(scrollRegistration?.[2]).toEqual({ passive: true })
      const scrollHandler = scrollRegistration?.[1]

      Object.defineProperty(window, 'scrollY', { configurable: true, writable: true, value: 24 })
      window.dispatchEvent(new Event('scroll'))
      await waitFor(() => expect(header.classList.contains('app-bar-scrolled')).toBe(true))

      // Switching tabs resets scroll state cleanly
      await fireEvent.click(screen.getByRole('button', { name: 'Settings' }))
      await waitFor(() => expect(header.classList.contains('app-bar-scrolled')).toBe(false))

      Object.defineProperty(window, 'scrollY', { configurable: true, writable: true, value: 4 })
      window.dispatchEvent(new Event('scroll'))
      await waitFor(() => expect(header.classList.contains('app-bar-scrolled')).toBe(false))

      unmount()
      expect(removeSpy).toHaveBeenCalledWith('scroll', scrollHandler)
    } finally {
      Object.defineProperty(window, 'scrollY', { configurable: true, writable: true, value: 0 })
    }
  })
})
