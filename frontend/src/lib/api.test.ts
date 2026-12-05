import { beforeEach, describe, expect, it, vi } from 'vitest'

const appMocks = vi.hoisted(() => ({
  AddJob: vi.fn(),
  CancelAllJobs: vi.fn(),
  CancelJob: vi.fn(),
  CheckForUpdate: vi.fn(),
  ClearFinishedJobs: vi.fn(),
  DeleteProfile: vi.fn(),
  DownloadUpdate: vi.fn(),
  GetCapabilities: vi.fn(),
  GetCurrentVersion: vi.fn(),
  GetJobs: vi.fn(),
  GetMaxConcurrency: vi.fn(),
  GetSettings: vi.fn(),
  GetSleepInhibitionStatus: vi.fn(),
  ListFonts: vi.fn(),
  ListProfiles: vi.fn(),
  ProbeFile: vi.fn(),
  RemoveJob: vi.fn(),
  RetryJob: vi.fn(),
  RevealInFolder: vi.fn(),
  SaveProfile: vi.fn(),
  SaveSettings: vi.fn(),
  SelectFFmpegPath: vi.fn(),
  SelectFiles: vi.fn(),
  SelectOutputDirectory: vi.fn(),
  SelectOutputFile: vi.fn(),
  StartQueue: vi.fn(),
}))

const runtimeMocks = vi.hoisted(() => ({
  listeners: new Map<string, Array<(...args: unknown[]) => void>>(),
  unsubs: new Map<string, ReturnType<typeof vi.fn>>(),
  EventsOn: vi.fn(),
  EventsOff: vi.fn(),
}))

vi.mock('../../wailsjs/go/main/App.js', () => appMocks)
vi.mock('../../wailsjs/runtime/runtime.js', () => ({
  EventsOn: runtimeMocks.EventsOn,
  EventsOff: runtimeMocks.EventsOff,
}))

import { api, subscribeFiles, subscribeJobs } from './api'

beforeEach(() => {
  vi.resetAllMocks()
  runtimeMocks.listeners.clear()
  runtimeMocks.unsubs.clear()
  runtimeMocks.EventsOn.mockImplementation((event: string, cb: (...args: unknown[]) => void) => {
    const list = runtimeMocks.listeners.get(event) ?? []
    list.push(cb)
    runtimeMocks.listeners.set(event, list)
    const unsub = vi.fn(() => {
      const current = runtimeMocks.listeners.get(event) ?? []
      runtimeMocks.listeners.set(event, current.filter(item => item !== cb))
    })
    runtimeMocks.unsubs.set(event, unsub)
    return unsub
  })
})

describe('Wails API boundary & subscriptions', () => {
  it('coalesces null SelectFiles response on native dialog cancel to an empty array', async () => {
    appMocks.SelectFiles.mockResolvedValueOnce(null)
    await expect(api.selectFiles()).resolves.toEqual([])
  })

  it('uses per-listener unsubscribe closures from EventsOn instead of global EventsOff', () => {
    const onJob = vi.fn()
    const onProgress = vi.fn()
    const onFiles = vi.fn()

    const stopJobs = subscribeJobs(onJob, onProgress)
    const stopFiles = subscribeFiles(onFiles)

    expect(runtimeMocks.EventsOn).toHaveBeenCalledWith('job:changed', expect.any(Function))
    expect(runtimeMocks.EventsOn).toHaveBeenCalledWith('job:progress', expect.any(Function))
    expect(runtimeMocks.EventsOn).toHaveBeenCalledWith('files:dropped', expect.any(Function))

    const jobListener = runtimeMocks.listeners.get('job:changed')![0]
    jobListener({ id: 'job-9', state: 'running', spec: { inputs: ['/a.mp4'], outputPath: '/b.mp4', profile: { id: 'p', name: 'P', container: 'mp4', video_encoder: 'libx264', audio_encoder: 'aac', video_options: null, audio_options: null }, audioStreams: null, encoderOptions: null }, progress: null, error: '' })
    expect(onJob).toHaveBeenCalledWith(expect.objectContaining({
      id: 'job-9',
      state: 'running',
      spec: expect.objectContaining({
        videoStream: null,
        subtitleStream: null,
        crop: null,
        audioStreams: [],
        encoderOptions: {},
        profile: expect.objectContaining({ video_options: {}, audio_options: {} }),
      }),
      progress: { frame: 0, outTime: 0, totalDuration: 0, speed: 0 },
    }))

    const filesListener = runtimeMocks.listeners.get('files:dropped')![0]
    filesListener(null)
    expect(onFiles).toHaveBeenCalledWith([])

    stopJobs()
    stopFiles()
    expect(runtimeMocks.EventsOff).not.toHaveBeenCalled()
    expect(runtimeMocks.unsubs.get('job:changed')).toHaveBeenCalledOnce()
    expect(runtimeMocks.unsubs.get('job:progress')).toHaveBeenCalledOnce()
    expect(runtimeMocks.unsubs.get('files:dropped')).toHaveBeenCalledOnce()
  })

  it('normalizes string sampleRate from Go ffprobe output and wires the 8 new bindings', async () => {
    appMocks.ProbeFile.mockResolvedValueOnce({
      path: '/a.mp4', name: 'a.mp4', container: 'mp4', durationSeconds: 10, sizeBytes: 1024,
      streams: [{ index: 1, type: 'audio', codec: 'aac', channels: 2, sampleRate: '48000' }],
    })
    const info = await api.probeFile('/a.mp4')
    expect(info.streams[0].sampleRate).toBe('48000')

    appMocks.DeleteProfile.mockResolvedValueOnce(undefined)
    await api.deleteProfile('custom-1')
    expect(appMocks.DeleteProfile).toHaveBeenCalledWith('custom-1')

    appMocks.RetryJob.mockResolvedValueOnce({ id: 'job-1', state: 'queued', spec: { inputs: ['/a.mp4'], outputPath: '/b.mp4', profile: {} }, progress: {}, error: '' })
    const retried = await api.retryJob('job-1')
    expect(retried.id).toBe('job-1')
    expect(retried.state).toBe('queued')

    appMocks.CancelAllJobs.mockResolvedValueOnce(undefined)
    await api.cancelAllJobs()
    expect(appMocks.CancelAllJobs).toHaveBeenCalledOnce()

    appMocks.ClearFinishedJobs.mockResolvedValueOnce(3)
    await expect(api.clearFinishedJobs()).resolves.toBe(3)

    appMocks.SelectOutputDirectory.mockResolvedValueOnce('/out')
    await expect(api.selectOutputDirectory()).resolves.toBe('/out')

    appMocks.SelectOutputFile.mockResolvedValueOnce('/out/clip.mp4')
    await expect(api.selectOutputFile('/out', 'clip.mp4')).resolves.toBe('/out/clip.mp4')

    appMocks.RevealInFolder.mockResolvedValueOnce(undefined)
    await api.revealInFolder('/out/clip.mp4')
    expect(appMocks.RevealInFolder).toHaveBeenCalledWith('/out/clip.mp4')

    appMocks.GetMaxConcurrency.mockResolvedValueOnce(8)
    await expect(api.getMaxConcurrency()).resolves.toBe(8)
  })
})
