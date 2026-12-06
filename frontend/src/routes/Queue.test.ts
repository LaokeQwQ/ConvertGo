import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte'
import Queue from './Queue.svelte'
import { capabilities, job, media, profile } from '../test/fixtures'
import type { Job, Progress, QueueStatus } from '../lib/types'

const state = vi.hoisted(() => ({
  onJob: null as ((value: Job) => void) | null,
  onProgress: null as ((id: string, value: Progress) => void) | null,
  onFiles: null as ((paths: string[]) => void) | null,
  onQueueStatus: null as ((status: QueueStatus) => void) | null,
  api: {
    getJobs: vi.fn(),
    getQueueStatus: vi.fn(),
    listProfiles: vi.fn(),
    selectFiles: vi.fn(),
    probeFile: vi.fn(),
    getCapabilities: vi.fn(),
    addJob: vi.fn(),
    startQueue: vi.fn(),
    pauseQueue: vi.fn(),
    cancelJob: vi.fn(),
    cancelAllJobs: vi.fn(),
    clearFinishedJobs: vi.fn(),
    removeJob: vi.fn(),
    retryJob: vi.fn(),
    retryFailedJobs: vi.fn(),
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
  subscribeQueueStatus: (onStatus: typeof state.onQueueStatus) => {
    state.onQueueStatus = onStatus
    return vi.fn()
  },
}))

beforeEach(() => {
  vi.resetAllMocks()
  state.onJob = null
  state.onProgress = null
  state.onFiles = null
  state.onQueueStatus = null
  state.api.getJobs.mockResolvedValue([])
  state.api.getQueueStatus.mockResolvedValue({ started: false, paused: false })
  state.api.listProfiles.mockResolvedValue([profile])
  state.api.getCapabilities.mockResolvedValue(capabilities)
  state.api.selectFiles.mockResolvedValue([media.path])
  state.api.probeFile.mockResolvedValue(media)
  state.api.addJob.mockImplementation(async spec => ({ ...job(), spec }))
  state.api.startQueue.mockResolvedValue(undefined)
  state.api.pauseQueue.mockResolvedValue(undefined)
  state.api.cancelJob.mockResolvedValue(undefined)
  state.api.cancelAllJobs.mockResolvedValue(undefined)
  state.api.clearFinishedJobs.mockResolvedValue(1)
  state.api.removeJob.mockResolvedValue(undefined)
  state.api.retryJob.mockImplementation(async id => ({ ...job('queued'), id, error: '' }))
  state.api.retryFailedJobs.mockResolvedValue(0)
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

  it('deduplicates empty-state CTAs, renders format pills and GPU readiness, and restores header actions after adding files', async () => {
    state.api.getCapabilities.mockResolvedValue({
      ...capabilities,
      videoEncoders: [
        { name: 'libx264', codec: 'h264', hardware: false, backend: '' },
        { name: 'h264_nvenc', codec: 'h264', hardware: true, backend: 'nvenc' },
      ],
      hardwareDecoders: [{ name: 'cuda', codec: '*', hardware: true, backend: 'cuda' }],
    })

    const { container } = render(Queue, { locale: 'en-US' })
    expect(await screen.findByText('No files in the queue')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Add files' })).toHaveLength(1)
    expect(screen.getAllByRole('button', { name: 'Enter paths' })).toHaveLength(1)
    expect(container.querySelector('.screen-heading .button-row')).toBeNull()
    expect(screen.getByText('MP4')).toBeTruthy()
    expect(screen.getByText('FLAC')).toBeTruthy()
    expect(await screen.findByText('GPU acceleration ready: NVENC, CUDA')).toBeTruthy()

    await addSource()
    expect(container.querySelector('.screen-heading .button-row')).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Add files' })).toHaveLength(1)
    // Source card shows container badge, resolution chip, and parent folder instead of duplicated full file path
    expect(screen.getByText('MP4')).toBeTruthy()
    expect(screen.getByText('1920×1080')).toBeTruthy()
    expect(screen.getByText('/media')).toBeTruthy()
  })

  it('supports pausing and resuming the queue with live status pills', async () => {
    state.api.getJobs.mockResolvedValue([
      { ...job('running'), id: 'job-1' },
      { ...job('queued'), id: 'job-2', spec: { ...job().spec, outputPath: '/media/second_converted.mp4' } },
    ])
    state.api.getQueueStatus.mockResolvedValue({ started: true, paused: false })

    render(Queue, { locale: 'en-US' })
    expect(await screen.findByText('Queue running')).toBeTruthy()
    const pauseBtn = await screen.findByRole('button', { name: 'Pause queue' })
    await fireEvent.click(pauseBtn)
    expect(state.api.pauseQueue).toHaveBeenCalledOnce()

    state.onQueueStatus?.({ started: true, paused: true })
    expect(await screen.findByText('Queue paused')).toBeTruthy()
    const resumeBtn = await screen.findByRole('button', { name: 'Resume queue' })
    await fireEvent.click(resumeBtn)
    expect(state.api.startQueue).toHaveBeenCalledOnce()
  })

  it('renders job filter strip and batch progress summary for multi-job queues', async () => {
    state.api.getJobs.mockResolvedValue([
      { ...job('running'), id: 'job-1', spec: { ...job().spec, outputPath: '/media/running_out.mp4' } },
      { ...job('completed'), id: 'job-2', spec: { ...job().spec, outputPath: '/media/done_out.mp4' } },
      { ...job('failed'), id: 'job-3', spec: { ...job().spec, outputPath: '/media/failed_out.mp4' } },
    ])

    render(Queue, { locale: 'en-US' })
    expect(await screen.findByText('running_out.mp4')).toBeTruthy()
    expect(screen.getByText('done_out.mp4')).toBeTruthy()
    expect(screen.getByText('failed_out.mp4')).toBeTruthy()
    expect(screen.getByText('Completed 1/3')).toBeTruthy()

    await fireEvent.click(screen.getByRole('button', { name: /Failed\s+1/ }))
    expect(screen.getByText('failed_out.mp4')).toBeTruthy()
    expect(screen.queryByText('running_out.mp4')).toBeNull()
    expect(screen.queryByText('done_out.mp4')).toBeNull()

    await fireEvent.click(screen.getByRole('button', { name: /Queued\s+0/ }))
    expect(screen.getByText('No jobs match this filter.')).toBeTruthy()

    await fireEvent.click(screen.getByRole('button', { name: /All\s+3/ }))
    expect(screen.getByText('running_out.mp4')).toBeTruthy()
  })

  it('retries all failed jobs and transitions them back to queued on job:changed', async () => {
    const onToast = vi.fn()
    const f1Queued = { ...job('queued'), id: 'job-f1', error: '', spec: { ...job().spec, outputPath: '/media/f1.mp4' } }
    const f2Queued = { ...job('queued'), id: 'job-f2', error: '', spec: { ...job().spec, outputPath: '/media/f2.mp4' } }
    state.api.getJobs
      .mockResolvedValueOnce([
        { ...job('failed'), id: 'job-f1', error: 'Boom 1', spec: { ...job().spec, outputPath: '/media/f1.mp4' } },
        { ...job('failed'), id: 'job-f2', error: 'Boom 2', spec: { ...job().spec, outputPath: '/media/f2.mp4' } },
      ])
      .mockResolvedValueOnce([f1Queued, f2Queued])
    state.api.retryFailedJobs.mockImplementation(async () => {
      state.onJob?.(f1Queued)
      state.onJob?.(f2Queued)
      return 2
    })

    render(Queue, { locale: 'en-US', onToast })
    const retryAllBtn = await screen.findByRole('button', { name: 'Retry failed' })
    await fireEvent.click(retryAllBtn)

    await waitFor(() => expect(state.api.retryFailedJobs).toHaveBeenCalledOnce())
    expect(onToast).toHaveBeenCalledWith('info', 'Re-queued 2 failed job(s).')
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Retry failed' })).toBeNull())
  })

  it('displays compression delta and elapsed time on completed jobs and copies failed job errors', async () => {
    const onToast = vi.fn()
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })

    state.api.getJobs.mockResolvedValue([
      {
        ...job('completed'),
        id: 'job-done',
        inputSizeBytes: 155189248, // ~148.0 MiB
        outputSizeBytes: 44354765, // ~42.3 MiB (-71%)
        elapsedMs: 78000, // 00:01:18
        spec: { ...job().spec, outputPath: '/media/compressed.mp4' },
      },
      {
        ...job('failed'),
        id: 'job-err',
        error: 'Encoder initialization failed',
        spec: { ...job().spec, outputPath: '/media/broken.mp4' },
      },
    ])

    render(Queue, { locale: 'en-US', onToast })
    expect(await screen.findByText('148.0 MiB → 42.3 MiB')).toBeTruthy()
    expect(screen.getByText('-71%')).toBeTruthy()
    expect(screen.getByText('Elapsed 00:01:18')).toBeTruthy()

    await fireEvent.click(screen.getByRole('button', { name: 'Copy error' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('Encoder initialization failed'))
    expect(onToast).toHaveBeenCalledWith('info', 'Error copied to clipboard.')
  })

  it('syncs quick quality presets, audio bitrate chips, resolution presets, trim labels, and HW/SW counterpart toggle', async () => {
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

    // Quality chips start synced to crf=23 (Balanced)
    const balancedBtn = screen.getByRole('button', { name: 'Balanced' })
    expect(balancedBtn.getAttribute('aria-pressed')).toBe('true')
    await fireEvent.click(screen.getByRole('button', { name: 'High' }))
    const videoOpts = screen.getByLabelText('Video encoder options') as HTMLTextAreaElement
    expect(videoOpts.value).toBe('crf=18')
    expect(screen.getByRole('button', { name: 'High' }).getAttribute('aria-pressed')).toBe('true')

    // Manual textarea edit syncs back to quality chip
    await fireEvent.input(videoOpts, { target: { value: 'pix_fmt=yuv420p\ncrf=28' } })
    expect(screen.getByRole('button', { name: 'Compact' }).getAttribute('aria-pressed')).toBe('true')

    // Audio bitrate chips start synced to b:a=192k and sync two-way
    expect(screen.getByRole('button', { name: '192k' }).getAttribute('aria-pressed')).toBe('true')
    await fireEvent.click(screen.getByRole('button', { name: '320k' }))
    const audioOpts = screen.getByLabelText('Audio encoder options') as HTMLTextAreaElement
    expect(audioOpts.value).toBe('b:a=320k')
    await fireEvent.input(audioOpts, { target: { value: 'b:a=128k' } })
    expect(screen.getByRole('button', { name: '128k' }).getAttribute('aria-pressed')).toBe('true')

    // One-click HW <-> SW counterpart toggle
    const hwToggle = screen.getByRole('button', { name: 'Use hardware (h264_nvenc)' })
    await fireEvent.click(hwToggle)
    expect((screen.getByLabelText('Video encoder') as HTMLSelectElement).value).toBe('h264_nvenc')
    expect(screen.getByRole('button', { name: 'Use software (libx264)' })).toBeTruthy()
    await fireEvent.click(screen.getByRole('button', { name: 'Balanced' }))
    expect(videoOpts.value).toBe('cq=24')

    await fireEvent.click(screen.getByRole('button', { name: 'Use software (libx264)' }))
    expect((screen.getByLabelText('Video encoder') as HTMLSelectElement).value).toBe('libx264')

    // Quick resolution presets & fixed trim labels
    expect(screen.getByLabelText('Start time (s)')).toBeTruthy()
    expect(screen.getByLabelText('End time (s, 0 for end)')).toBeTruthy()
    await fireEvent.click(screen.getByRole('button', { name: '1080p' }))
    expect((screen.getByLabelText('Width (px)') as HTMLInputElement).value).toBe('-2')
    expect((screen.getByLabelText('Height (px)') as HTMLInputElement).value).toBe('1080')
    expect(screen.getByRole('button', { name: '1080p' }).getAttribute('aria-pressed')).toBe('true')

    // Inline Reset filters clears dimensions back to Original (0 / 0)
    await fireEvent.click(screen.getByRole('button', { name: 'Reset filters' }))
    expect((screen.getByLabelText('Width (px)') as HTMLInputElement).value).toBe('0')
    expect((screen.getByLabelText('Height (px)') as HTMLInputElement).value).toBe('0')
    expect(screen.getByRole('button', { name: 'Original' }).getAttribute('aria-pressed')).toBe('true')
  })

  it('offers one-click audio preset switch buttons when all staged sources are audio-only', async () => {
    const audioOnlyMedia = {
      path: '/media/podcast.wav',
      name: 'podcast.wav',
      container: 'wav',
      durationSeconds: 300,
      sizeBytes: 2048000,
      streams: [{ index: 0, type: 'audio', codec: 'pcm_s16le', channels: 2, sampleRate: 48000 }],
    }
    const aacProfile = {
      id: 'audio-aac', name: 'AAC audio', container: 'mp4', video_encoder: '', audio_encoder: 'aac',
      video_options: {}, audio_options: { 'b:a': '192k' },
    }
    const flacProfile = {
      id: 'audio-flac', name: 'FLAC audio', container: 'flac', video_encoder: '', audio_encoder: 'flac',
      video_options: {}, audio_options: {},
    }
    state.api.getCapabilities.mockResolvedValue({
      ...capabilities,
      containers: ['mp4', 'flac'],
      audioEncoders: [
        { name: 'aac', codec: 'aac', hardware: false, backend: '' },
        { name: 'flac', codec: 'flac', hardware: false, backend: '' },
      ],
    })
    state.api.listProfiles.mockResolvedValue([profile, aacProfile, flacProfile])
    state.api.selectFiles.mockResolvedValue([audioOnlyMedia.path])
    state.api.probeFile.mockResolvedValue(audioOnlyMedia)

    render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()

    expect(await screen.findByText(/Selected sources have no video stream/)).toBeTruthy()
    const aacBtn = screen.getByRole('button', { name: 'AAC audio' })
    expect(screen.getByRole('button', { name: 'FLAC audio' })).toBeTruthy()

    await fireEvent.click(aacBtn)
    expect((screen.getByLabelText('Video encoder') as HTMLSelectElement).value).toBe('')
    expect((screen.getByLabelText('Audio encoder') as HTMLSelectElement).value).toBe('aac')
    expect(screen.queryByText(/Selected sources have no video stream/)).toBeNull()
  })

  it('renders clean Chinese trim labels without duplicate seconds suffix', async () => {
    render(Queue, { locale: 'zh-CN' })
    await screen.findByText('队列中还没有文件')
    await fireEvent.click(screen.getByRole('button', { name: '添加文件' }))
    await screen.findByLabelText('输出文件')
    expect(screen.getByLabelText('起始时间（秒）')).toBeTruthy()
    expect(screen.getByLabelText('结束时间（秒，0 表示结尾）')).toBeTruthy()
  })

  it('keeps conversion-header, conversion-body, and conversion-footer as direct non-fieldset children of conversion-section', async () => {
    const { container } = render(Queue, { locale: 'en-US' })
    await screen.findByText('No files in the queue')
    await addSource()

    const section = container.querySelector('.conversion-section')
    expect(section).toBeTruthy()
    const directClasses = Array.from(section!.children).map(el => el.className)
    expect(directClasses).toEqual(['conversion-header', 'conversion-body', 'conversion-footer'])
    expect(section!.querySelector(':scope > fieldset')).toBeNull()
    expect(section!.querySelector('.conversion-body > fieldset.conversion-fieldset')).toBeTruthy()
  })

  it('reconciles a concurrently failed job retried by retryFailedJobs into queued via getJobs()', async () => {
    const f1Failed = { ...job('failed'), id: 'job-1', error: 'Old error', spec: { ...job().spec, outputPath: '/media/one.mp4' } }
    const j2Running = { ...job('running'), id: 'job-2', spec: { ...job().spec, outputPath: '/media/two.mp4' } }
    const j2Failed = { ...job('failed'), id: 'job-2', error: 'Concurrent boom', spec: { ...job().spec, outputPath: '/media/two.mp4' } }
    const f1Queued = { ...job('queued'), id: 'job-1', error: '', spec: { ...job().spec, outputPath: '/media/one.mp4' } }
    const j2Queued = { ...job('queued'), id: 'job-2', error: '', spec: { ...job().spec, outputPath: '/media/two.mp4' } }

    state.api.getJobs
      .mockResolvedValueOnce([f1Failed, j2Running])
      .mockResolvedValueOnce([f1Queued, j2Queued])

    state.api.retryFailedJobs.mockImplementation(async () => {
      // job-2 fails right before backend locks RetryFailedJobs, so backend retries both job-1 and job-2
      state.onJob?.(j2Failed)
      state.onJob?.(f1Queued)
      state.onJob?.(j2Queued)
      return 2
    })

    render(Queue, { locale: 'en-US' })
    const retryAllBtn = await screen.findByRole('button', { name: 'Retry failed' })
    await fireEvent.click(retryAllBtn)

    await waitFor(() => expect(state.api.getJobs).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Retry failed' })).toBeNull())
    expect(screen.queryByText('Concurrent boom')).toBeNull()
    expect(screen.getAllByText('Queued').length).toBeGreaterThanOrEqual(2)
  })

  it('mutually excludes single-job Retry and batch Retry failed while either request is in-flight', async () => {
    const f1 = { ...job('failed'), id: 'job-1', error: 'Err 1', spec: { ...job().spec, outputPath: '/media/a.mp4' } }
    const f2 = { ...job('failed'), id: 'job-2', error: 'Err 2', spec: { ...job().spec, outputPath: '/media/b.mp4' } }
    const f1Queued = { ...job('queued'), id: 'job-1', error: '', spec: { ...job().spec, outputPath: '/media/a.mp4' } }
    const f2Queued = { ...job('queued'), id: 'job-2', error: '', spec: { ...job().spec, outputPath: '/media/b.mp4' } }

    const singleDeferred = Promise.withResolvers<Job>()
    const batchDeferred = Promise.withResolvers<number>()
    state.api.getJobs
      .mockResolvedValueOnce([f1, f2])
      .mockResolvedValueOnce([f1Queued, f2Queued])
    state.api.retryJob.mockReturnValueOnce(singleDeferred.promise)
    state.api.retryFailedJobs.mockReturnValueOnce(batchDeferred.promise)

    render(Queue, { locale: 'en-US' })
    const retryButtons = await screen.findAllByRole('button', { name: 'Retry' })
    const retryFailedBtn = screen.getByRole('button', { name: 'Retry failed' }) as HTMLButtonElement

    // Starting single-job retry disables batch Retry failed
    const singleClick = fireEvent.click(retryButtons[0])
    await waitFor(() => expect(retryFailedBtn.disabled).toBe(true))
    singleDeferred.resolve(f1Queued)
    await singleClick

    await waitFor(() => expect((screen.getByRole('button', { name: 'Retry failed' }) as HTMLButtonElement).disabled).toBe(false))

    // Starting batch Retry failed disables remaining per-job Retry button
    const batchClick = fireEvent.click(screen.getByRole('button', { name: 'Retry failed' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Retry' }) as HTMLButtonElement).disabled).toBe(true))
    batchDeferred.resolve(1)
    await batchClick

    await waitFor(() => expect(screen.queryByRole('button', { name: 'Retry failed' })).toBeNull())
  })

  it('cleans up retriedJobIds for conflict-skipped failed jobs so stale non-terminal events cannot overwrite them', async () => {
    const f1 = { ...job('failed'), id: 'job-1', error: 'Retried err', spec: { ...job().spec, outputPath: '/media/ok.mp4' } }
    const f2Skipped = { ...job('failed'), id: 'job-2', error: 'Output conflict', spec: { ...job().spec, outputPath: '/media/conflict.mp4' } }
    const f1Queued = { ...job('queued'), id: 'job-1', error: '', spec: { ...job().spec, outputPath: '/media/ok.mp4' } }

    state.api.getJobs
      .mockResolvedValueOnce([f1, f2Skipped])
      .mockResolvedValueOnce([f1Queued, f2Skipped])
    state.api.retryFailedJobs.mockImplementation(async () => {
      // Backend retries job-1 and skips job-2 due to path conflict
      state.onJob?.(f1Queued)
      return 1
    })

    render(Queue, { locale: 'en-US' })
    await fireEvent.click(await screen.findByRole('button', { name: 'Retry failed' }))
    await waitFor(() => expect(state.api.getJobs).toHaveBeenCalledTimes(2))

    // Stale late non-terminal event for conflict-skipped job-2 must be ignored (no leaked retriedJobIds token)
    state.onJob?.({ ...job('running'), id: 'job-2', error: '', spec: { ...job().spec, outputPath: '/media/conflict.mp4' } })
    await waitFor(() => expect(screen.getByText('Output conflict')).toBeTruthy())
    expect(screen.queryByText('Encoding')).toBeNull()
  })
})


