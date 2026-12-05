import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte'
import Queue from './Queue.svelte'
import { capabilities, job, media, profile } from '../test/fixtures'
import type { Job, Progress } from '../lib/types'

const state = vi.hoisted(() => ({
  onJob: null as ((value: Job) => void) | null,
  onProgress: null as ((id: string, value: Progress) => void) | null,
  onFiles: null as ((paths: string[]) => void) | null,
  api: {
    getJobs: vi.fn(),
    listProfiles: vi.fn(),
    selectFiles: vi.fn(),
    probeFile: vi.fn(),
    getCapabilities: vi.fn(),
    addJob: vi.fn(),
    startQueue: vi.fn(),
    cancelJob: vi.fn(),
    cancelAllJobs: vi.fn(),
    clearFinishedJobs: vi.fn(),
    removeJob: vi.fn(),
    retryJob: vi.fn(),
    saveProfile: vi.fn(),
    deleteProfile: vi.fn(),
    selectOutputDirectory: vi.fn(),
    selectOutputFile: vi.fn(),
    revealInFolder: vi.fn(),
  },
}))

vi.mock('../lib/api', () => ({
  api: state.api,
  errorText: (cause: unknown) => cause instanceof Error ? cause.message : String(cause),
  subscribeJobs: (changed: typeof state.onJob, progress: typeof state.onProgress) => {
    state.onJob = changed
    state.onProgress = progress
    return vi.fn()
  },
  subscribeFiles: (files: typeof state.onFiles) => {
    state.onFiles = files
    return vi.fn()
  },
}))

beforeEach(() => {
  vi.resetAllMocks()
  state.api.getJobs.mockResolvedValue([])
  state.api.listProfiles.mockResolvedValue([profile])
  state.api.getCapabilities.mockResolvedValue(capabilities)
  state.api.selectFiles.mockResolvedValue([media.path])
  state.api.probeFile.mockResolvedValue(media)
  state.api.addJob.mockImplementation(async spec => ({ ...job(), spec }))
  state.api.startQueue.mockResolvedValue(undefined)
  state.api.cancelJob.mockResolvedValue(undefined)
  state.api.cancelAllJobs.mockResolvedValue(undefined)
  state.api.clearFinishedJobs.mockResolvedValue(1)
  state.api.removeJob.mockResolvedValue(undefined)
  state.api.retryJob.mockImplementation(async id => ({ ...job('queued'), id, error: '' }))
  state.api.saveProfile.mockResolvedValue(undefined)
  state.api.deleteProfile.mockResolvedValue(undefined)
  state.api.selectOutputDirectory.mockResolvedValue('/exports')
  state.api.selectOutputFile.mockResolvedValue('/exports/custom.mp4')
  state.api.revealInFolder.mockResolvedValue(undefined)
})

async function addSource() {
  await fireEvent.click(screen.getAllByRole('button', { name: 'Add files' })[0])
  await screen.findByLabelText('Output file')
}

describe('queue states and real operations', () => {
  it('shows a specific empty state and a native file add action', async () => {
    render(Queue, { locale: 'en-US' })
    expect(await screen.findByText('No files in the queue')).toBeTruthy()
    await addSource()
    expect(state.api.selectFiles).toHaveBeenCalledOnce()
    expect(state.api.probeFile).toHaveBeenCalledWith(media.path)
  })

  it('handles cancelling the native file picker without opening manual path editor or errors', async () => {
    state.api.selectFiles.mockResolvedValueOnce([])
    render(Queue, { locale: 'en-US' })
    expect(await screen.findByText('No files in the queue')).toBeTruthy()
    await fireEvent.click(screen.getAllByRole('button', { name: 'Add files' })[0])
    await waitFor(() => expect(state.api.selectFiles).toHaveBeenCalledOnce())
    expect(screen.queryByLabelText('Local file paths, one per line')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('shows queue loading and recovers from a backend error', async () => {
    const deferred = Promise.withResolvers<Job[]>()
    state.api.getJobs.mockReturnValueOnce(deferred.promise)
    render(Queue, { locale: 'en-US' })
    expect(screen.getByText('Loading the conversion queue…')).toBeTruthy()
    deferred.reject(new Error('Queue unavailable'))
    expect(await screen.findByText('Queue unavailable')).toBeTruthy()
    await fireEvent.click(screen.getByRole('button', { name: 'Reload queue' }))
    expect(await screen.findByText('No files in the queue')).toBeTruthy()
  })

  it('preserves running jobs when job:progress arrives before loadQueue finishes', async () => {
    const deferred = Promise.withResolvers<Job[]>()
    state.api.getJobs.mockReturnValueOnce(deferred.promise)
    render(Queue, { locale: 'en-US' })
    expect(screen.getByText('Loading the conversion queue…')).toBeTruthy()

    // Progress arrives while loadQueue is still in-flight
    state.onProgress?.('job-1', { frame: 250, outTime: 72e9, totalDuration: 120e9, speed: 2.5 })
    deferred.resolve([job('running')])

    const bar = await screen.findByRole('progressbar')
    expect(bar.getAttribute('aria-valuenow')).toBe('60')
  })

  it('does not let addJob resolution regress a newer job:changed event back to queued', async () => {
    const deferred = Promise.withResolvers<Job>()
    state.api.addJob.mockReturnValueOnce(deferred.promise)
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()

    const clickPromise = fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledOnce())
    // Backend worker transitions job to running before AddJob RPC returns
    state.onJob?.(job('running'))
    deferred.resolve(job('queued'))
    await clickPromise

    expect(await screen.findByText('Encoding')).toBeTruthy()
    expect(screen.queryByText('Queued')).toBeNull()
  })

  it('ignores late progress and non-terminal events on terminal jobs', async () => {
    state.api.getJobs.mockResolvedValue([job('completed')])
    render(Queue, { locale: 'en-US' })
    const bar = await screen.findByRole('progressbar')
    expect(bar.getAttribute('aria-valuenow')).toBe('100')

    state.onProgress?.('job-1', { frame: 50, outTime: 10e9, totalDuration: 120e9, speed: 1 })
    state.onJob?.(job('running'))
    await waitFor(() => expect(screen.getByRole('progressbar').getAttribute('aria-valuenow')).toBe('100'))
    expect(screen.getByText('Completed')).toBeTruthy()
  })

  it('shows per-file probing, failure and retry without inventing metadata', async () => {
    const deferred = Promise.withResolvers<typeof media>()
    state.api.probeFile.mockReturnValueOnce(deferred.promise)
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await fireEvent.click(screen.getAllByRole('button', { name: 'Add files' })[0])
    expect(await screen.findByText('Inspecting media…')).toBeTruthy()
    deferred.reject(new Error('File does not exist'))
    expect(await screen.findByText('File does not exist')).toBeTruthy()
    await fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByLabelText('Output file')).toBeTruthy()
  })

  it('adds a validated job with the approved stream, duration and overwrite defaults', async () => {
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledOnce())
    expect(state.api.addJob.mock.calls[0][0]).toMatchObject({
      inputs: [media.path], mode: 'individual', videoStream: null, audioStreams: [],
      trimStart: 0, trimEnd: 0, subtitleMode: 'none', overwriteConfirmed: false,
    })
    await fireEvent.click(await screen.findByRole('button', { name: 'Start queue' }))
    expect(state.api.startQueue).toHaveBeenCalledOnce()
  })

  it('supports one-click Add & start primary CTA', async () => {
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()
    await fireEvent.click(screen.getByRole('button', { name: 'Add & start' }))
    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledOnce())
    await waitFor(() => expect(state.api.startQueue).toHaveBeenCalledOnce())
  })

  it('shows an accessible in-app overwrite dialog and retries with confirmation on Replace', async () => {
    state.api.addJob.mockRejectedValueOnce(new Error('OUTPUT_EXISTS: /media/source_converted.mp4'))
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))

    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toContain('/media/source_converted.mp4')
    await fireEvent.click(screen.getByRole('button', { name: 'Replace' }))

    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledTimes(2))
    expect(state.api.addJob.mock.calls[0][0].overwriteConfirmed).toBe(false)
    expect(state.api.addJob.mock.calls[1][0].overwriteConfirmed).toBe(true)
  })

  it('keeps the source intact when overwrite dialog is cancelled', async () => {
    state.api.addJob.mockRejectedValueOnce(new Error('OUTPUT_EXISTS: /media/source_converted.mp4'))
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))

    await screen.findByRole('dialog')
    await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))

    await screen.findByRole('alert')
    expect(state.api.addJob).toHaveBeenCalledOnce()
    expect(screen.getByLabelText('Output file')).toBeTruthy()
  })

  it('supports Skip and Replace all in multi-file overwrite dialogs', async () => {
    state.api.selectFiles.mockResolvedValue(['/media/a.mp4', '/media/b.mp4'])
    state.api.probeFile.mockImplementation(async path => ({ ...media, path, name: path.split('/').pop()! }))
    state.api.addJob
      .mockRejectedValueOnce(new Error('OUTPUT_EXISTS: /media/a_converted.mp4'))
      .mockRejectedValueOnce(new Error('OUTPUT_EXISTS: /media/b_converted.mp4'))
      .mockImplementationOnce(async spec => ({ ...job(), id: 'job-b', spec }))

    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await fireEvent.click(screen.getAllByRole('button', { name: 'Add files' })[0])
    await waitFor(() => expect(screen.getAllByLabelText('Output file')).toHaveLength(2))

    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    await screen.findByRole('dialog')
    await fireEvent.click(screen.getByRole('button', { name: 'Skip' }))
    await screen.findByRole('dialog')
    await fireEvent.click(screen.getByRole('button', { name: 'Replace' }))

    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledTimes(3))
    // First source was skipped so it stays staged; second was enqueued
    expect(screen.getAllByLabelText('Output file')).toHaveLength(1)
  })

  it('subscribes to running progress, cancels, retries failed jobs, and clears finished jobs', async () => {
    state.api.getJobs.mockResolvedValue([job('running')])
    render(Queue, { locale: 'en-US' })
    const cancel = await screen.findByRole('button', { name: 'Cancel' })
    expect(screen.getByRole('progressbar').getAttribute('aria-valuenow')).toBe('25')
    state.onProgress?.('job-1', { frame: 200, outTime: 60e9, totalDuration: 120e9, speed: 2 })
    await waitFor(() => expect(screen.getByRole('progressbar').getAttribute('aria-valuenow')).toBe('50'))

    await fireEvent.click(cancel)
    expect(state.api.cancelJob).toHaveBeenCalledWith('job-1')
    expect(screen.getByRole('button', { name: 'Cancelling…' })).toBeTruthy()

    state.onJob?.(job('failed'))
    const retryBtn = await screen.findByRole('button', { name: 'Retry' })
    await fireEvent.click(retryBtn)
    expect(state.api.retryJob).toHaveBeenCalledWith('job-1')
    expect(await screen.findByText('Queued')).toBeTruthy()

    state.onJob?.(job('completed'))
    await fireEvent.click(await screen.findByRole('button', { name: 'Reveal in folder' }))
    expect(state.api.revealInFolder).toHaveBeenCalledWith('/media/source_converted.mp4')

    await fireEvent.click(screen.getByRole('button', { name: 'Clear finished' }))
    expect(state.api.clearFinishedJobs).toHaveBeenCalledOnce()
  })

  it('blocks job start when persisted settings are invalid', async () => {
    state.api.getJobs.mockResolvedValue([job()])
    render(Queue, { locale: 'en-US', blocked: true })
    const start = await screen.findByRole('button', { name: 'Start queue' })
    expect((start as HTMLButtonElement).disabled).toBe(true)
    expect(state.api.startQueue).not.toHaveBeenCalled()
  })

  it('does not enqueue incompatible concatenate inputs', async () => {
    state.api.selectFiles.mockResolvedValue([media.path, '/media/second.mp4'])
    state.api.probeFile.mockImplementation(async path => path === media.path ? media : { ...media, path, streams: [{ ...media.streams[0], width: 1280 }] })
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await fireEvent.click(screen.getAllByRole('button', { name: 'Add files' })[0])
    await waitFor(() => expect(screen.getAllByLabelText('Output file')).toHaveLength(2))
    await fireEvent.change(screen.getByLabelText('Conversion mode'), { target: { value: 'concatenate' } })
    await fireEvent.input(screen.getByLabelText('Output file'), { target: { value: '/media/joined.mp4' } })
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    expect(await screen.findByText(/Cannot concatenate/)).toBeTruthy()
    expect(state.api.addJob).not.toHaveBeenCalled()
  })

  it('clears video_options when switching to No video or a different encoder family, and preserves options on container change', async () => {
    state.api.getCapabilities.mockResolvedValue({
      ...capabilities,
      videoEncoders: [
        { name: 'libx264', codec: 'h264', hardware: false, backend: '' },
        { name: 'h264_nvenc', codec: 'h264', hardware: true, backend: 'nvenc' },
      ],
    })
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()

    // Container change preserves video_options
    await fireEvent.change(screen.getByLabelText('Container'), { target: { value: 'matroska' } })
    expect((screen.getByLabelText('Video encoder options') as HTMLTextAreaElement).value).toBe('crf=23')

    // Switching libx264 -> h264_nvenc clears incompatible crf=23
    await fireEvent.change(screen.getByLabelText('Video encoder'), { target: { value: 'h264_nvenc' } })
    expect((screen.getByLabelText('Video encoder options') as HTMLTextAreaElement).value).toBe('')

    // Switching to No video keeps video_options empty and disabled
    await fireEvent.change(screen.getByLabelText('Video encoder'), { target: { value: '' } })
    expect((screen.getByLabelText('Video encoder options') as HTMLTextAreaElement).disabled).toBe(true)
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledOnce())
    expect(state.api.addJob.mock.calls[0][0].profile.video_options).toEqual({})
  })

  it('prunes stale audioStreams across batches so Batch 2 does not fail invisibly', async () => {
    const mediaTwoAudio = {
      ...media,
      path: '/media/two-audio.mp4',
      streams: [
        { index: 0, type: 'video', codec: 'h264', width: 1920, height: 1080, frameRate: '24/1' },
        { index: 1, type: 'audio', codec: 'aac', channels: 2, sampleRate: '48000' },
        { index: 2, type: 'audio', codec: 'aac', channels: 2, sampleRate: '48000' },
      ],
    }
    state.api.selectFiles.mockResolvedValueOnce([mediaTwoAudio.path]).mockResolvedValueOnce([media.path])
    state.api.probeFile.mockResolvedValueOnce(mediaTwoAudio).mockResolvedValueOnce(media)

    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()

    const audioChecks = screen.getAllByRole('checkbox').filter(el => el.closest('.audio-streams'))
    await fireEvent.click(audioChecks[1]) // Select audio stream #2
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledOnce())
    expect(state.api.addJob.mock.calls[0][0].audioStreams).toEqual([2])

    // Now add Batch 2 which only has audio stream #1
    await addSource()
    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    await waitFor(() => expect(state.api.addJob).toHaveBeenCalledTimes(2))
    expect(state.api.addJob.mock.calls[1][0].audioStreams).toEqual([])
  })

  it('cleans quoted Windows paths in manual path editor and deduplicates dropped paths case-insensitively', async () => {
    state.api.probeFile.mockImplementation(async path => ({ ...media, path, name: 'clip.mp4' }))
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')

    await fireEvent.click(screen.getByRole('button', { name: 'Enter paths' }))
    await fireEvent.input(screen.getByLabelText('Local file paths, one per line'), {
      target: { value: '"C:\\Media\\clip.mp4"\nc:/media/clip.mp4' },
    })
    await fireEvent.click(screen.getByRole('button', { name: 'Inspect files' }))

    await waitFor(() => expect(state.api.probeFile).toHaveBeenCalledTimes(1))
    expect(state.api.probeFile).toHaveBeenCalledWith('C:\\Media\\clip.mp4')
  })

  it('preserves an explicit encoder selection when a refreshed device capability disappears while keeping controls editable', async () => {
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()
    state.api.getCapabilities.mockResolvedValue({ ...capabilities, videoEncoders: [] })
    await fireEvent.click(screen.getByRole('button', { name: 'Refresh capabilities' }))
    expect(await screen.findByText(/no encoder was silently substituted/)).toBeTruthy()
    const videoSelect = screen.getByLabelText('Video encoder') as HTMLSelectElement
    expect(videoSelect.value).toBe('libx264')
    expect(videoSelect.disabled).toBe(false)
    expect((screen.getByRole('button', { name: 'Add to queue' }) as HTMLButtonElement).disabled).toBe(true)
    expect(state.api.addJob).not.toHaveBeenCalled()
  })

  it('allows saving and deleting a custom profile', async () => {
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()
    await fireEvent.input(screen.getByLabelText('Profile name'), { target: { value: 'My Preset' } })
    await fireEvent.click(screen.getByRole('button', { name: 'Save as local profile' }))
    await waitFor(() => expect(state.api.saveProfile).toHaveBeenCalledOnce())
    const savedId = state.api.saveProfile.mock.calls[0][0].id as string
    expect(savedId.startsWith('custom-')).toBe(true)

    const delBtn = await screen.findByRole('button', { name: 'Delete profile' })
    await fireEvent.click(delBtn)
    await waitFor(() => expect(state.api.deleteProfile).toHaveBeenCalledWith(savedId))
  })

  it('does not let stale retryJob IPC response overwrite a fast-fail terminal job:changed event', async () => {
    const deferred = Promise.withResolvers<Job>()
    state.api.getJobs.mockResolvedValue([job('failed')])
    state.api.retryJob.mockReturnValueOnce(deferred.promise)

    render(Queue, { locale: 'en-US' })
    const retryBtn = await screen.findByRole('button', { name: 'Retry' })
    const clickPromise = fireEvent.click(retryBtn)
    await waitFor(() => expect(state.api.retryJob).toHaveBeenCalledWith('job-1'))

    // Worker transitions job through queued -> probing -> failed before retryJob RPC resolves
    state.onJob?.({ ...job('queued'), error: '' })
    state.onJob?.({ ...job('probing'), error: '' })
    state.onJob?.({ ...job('failed'), error: 'Input file was deleted' })

    // Now the stale initial queued return value from RetryJob resolves
    deferred.resolve({ ...job('queued'), error: '' })
    await clickPromise

    expect(await screen.findByText('Input file was deleted')).toBeTruthy()
    expect(screen.getByText('Failed')).toBeTruthy()
    expect(screen.queryByText('Queued')).toBeNull()
  })

  it('disables stream copy in concatenate mode and rejects pre-selected copy on submit', async () => {
    state.api.selectFiles.mockResolvedValue([media.path, '/media/second.mp4'])
    state.api.probeFile.mockImplementation(async path => ({ ...media, path, name: path.split('/').pop()! }))
    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await fireEvent.click(screen.getAllByRole('button', { name: 'Add files' })[0])
    await waitFor(() => expect(screen.getAllByLabelText('Output file')).toHaveLength(2))

    await fireEvent.change(screen.getByLabelText('Video encoder'), { target: { value: 'copy' } })
    await fireEvent.change(screen.getByLabelText('Conversion mode'), { target: { value: 'concatenate' } })

    const videoSelect = screen.getByLabelText('Video encoder') as HTMLSelectElement
    const copyOption = Array.from(videoSelect.options).find(opt => opt.value === 'copy')
    expect(copyOption?.disabled).toBe(true)

    await fireEvent.click(screen.getByRole('button', { name: 'Add to queue' }))
    expect(await screen.findByText(/Stream copy is not supported in concatenate mode/)).toBeTruthy()
    expect(state.api.addJob).not.toHaveBeenCalled()
  })
})
