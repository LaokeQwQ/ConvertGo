package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"ConvertGo/internal/ffmpeg"
	"ConvertGo/internal/media"
	"ConvertGo/internal/model"
)

const progressEmitInterval = 120 * time.Millisecond

var (
	errManagerShutdown = errors.New("job manager is shut down")
	errJobNotFound     = errors.New("job not found")
	errJobNotRetryable = errors.New("only failed or cancelled jobs can be retried")
)

type OutputExistsError struct{ Path string }

func (e *OutputExistsError) Error() string { return "OUTPUT_EXISTS: " + e.Path }

type Manager struct {
	engine        *ffmpeg.Engine
	maxConcurrent int
	onJob         func(model.Job)
	onProgress    func(string, model.Progress)

	mu              sync.Mutex
	jobs            map[string]model.Job
	order           []string
	outputs         map[string]string
	cancel          map[string]context.CancelFunc
	contexts        map[string]context.Context
	activeJobs      int
	activeProcesses int
	lifeCtx         context.Context
	lifeCancel      context.CancelFunc
	shutdown        bool
	wake            chan struct{}
	processChanged  chan struct{}
	started         bool
	paused          bool
	workers         sync.WaitGroup

	// Ordered asynchronous job:changed dispatcher. Lock ordering is always
	// m.mu -> m.eventMu (never the reverse) to guarantee deadlock freedom.
	eventMu        sync.Mutex
	eventCond      *sync.Cond
	eventQueue     []model.Job
	eventSeq       uint64
	eventDelivered uint64
	eventStarted   bool
	eventClosed    bool
	eventSignal    chan struct{}
	eventDone      chan struct{}
}

func NewManager(engine *ffmpeg.Engine, maxConcurrent int, onJob func(model.Job), onProgress func(string, model.Progress)) (*Manager, error) {
	if engine == nil {
		return nil, errors.New("ffmpeg engine is required")
	}
	if maxConcurrent < 1 || maxConcurrent > runtime.NumCPU() {
		return nil, fmt.Errorf("max concurrent jobs must be between 1 and %d", runtime.NumCPU())
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	m := &Manager{
		engine:         engine,
		maxConcurrent:  maxConcurrent,
		onJob:          onJob,
		onProgress:     onProgress,
		jobs:           make(map[string]model.Job),
		outputs:        make(map[string]string),
		cancel:         make(map[string]context.CancelFunc),
		contexts:       make(map[string]context.Context),
		wake:           make(chan struct{}, runtime.NumCPU()),
		processChanged: make(chan struct{}),
		lifeCtx:        lifeCtx,
		lifeCancel:     lifeCancel,
		eventSignal:    make(chan struct{}, 1),
		eventDone:      make(chan struct{}),
	}
	m.eventCond = sync.NewCond(&m.eventMu)
	return m, nil
}

func (m *Manager) SetMaxConcurrent(max int) error {
	if max < 1 || max > runtime.NumCPU() {
		return fmt.Errorf("max concurrent jobs must be between 1 and %d", runtime.NumCPU())
	}
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return errManagerShutdown
	}
	m.maxConcurrent = max
	m.wakeProcessWaitersLocked()
	shouldWake := m.started && !m.paused
	m.mu.Unlock()
	if shouldWake {
		m.notifyWorkers()
	}
	return nil
}

func (m *Manager) SetEngine(engine *ffmpeg.Engine) error {
	if engine == nil {
		return errors.New("ffmpeg engine is required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shutdown {
		return errors.New("job manager is shut down")
	}
	for _, job := range m.jobs {
		if job.State == model.JobProbing || job.State == model.JobRunning {
			return errors.New("cannot change ffmpeg engine while a job is active")
		}
	}
	m.engine = engine
	return nil
}

func (m *Manager) HasActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeJobs > 0 || m.activeProcesses > 0 {
		return true
	}
	for _, job := range m.jobs {
		if job.State == model.JobProbing || job.State == model.JobRunning {
			return true
		}
	}
	return false
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	alreadyShutdown := m.shutdown
	var cancels []context.CancelFunc
	if !alreadyShutdown {
		m.shutdown = true
		m.lifeCancel()
		m.wakeProcessWaitersLocked()
		for _, id := range m.order {
			job, ok := m.jobs[id]
			if !ok {
				continue
			}
			if job.State == model.JobQueued {
				job.State = model.JobCancelled
				job.Error = ""
				m.jobs[id] = job
				m.releaseOutputLocked(id, job.Spec.OutputPath)
				m.enqueueJobEventLocked(job)
			}
			if cancel := m.cancel[id]; cancel != nil {
				cancels = append(cancels, cancel)
			}
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	m.workers.Wait()
	for {
		m.mu.Lock()
		if m.activeProcesses == 0 {
			m.mu.Unlock()
			break
		}
		changed := m.processChanged
		m.mu.Unlock()
		<-changed
	}
	m.closeEventDispatcher()
}

func (m *Manager) Add(spec model.JobSpec) (model.Job, error) {
	spec.ApplyDefaults()
	if err := spec.Validate(); err != nil {
		return model.Job{}, err
	}
	if spec.Mode == model.JobModeConcatenate && spec.SubtitleMode != model.SubtitleModeNone {
		return model.Job{}, errors.New("subtitle copy and burn-in are unavailable in concatenate mode")
	}
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return model.Job{}, errors.New("job manager is shut down")
	}
	engine, lifeCtx := m.engine, m.lifeCtx
	m.mu.Unlock()

	target, err := filepath.Abs(spec.OutputPath)
	if err != nil {
		return model.Job{}, fmt.Errorf("resolve output path: %w", err)
	}
	spec.OutputPath = target
	targetKey, err := outputKey(target)
	if err != nil {
		return model.Job{}, fmt.Errorf("resolve output path: %w", err)
	}

	resolvedInputs := make([]string, len(spec.Inputs))
	for i, input := range spec.Inputs {
		if err := media.ValidateLocalPath(input); err != nil {
			return model.Job{}, err
		}
		absoluteInput, err := filepath.Abs(input)
		if err != nil {
			return model.Job{}, fmt.Errorf("resolve input path: %w", err)
		}
		resolvedInputs[i] = absoluteInput
	}
	spec.Inputs = resolvedInputs

	if err := validateTarget(target, spec.Inputs); err != nil {
		return model.Job{}, err
	}
	if _, err := os.Lstat(target); err == nil && !spec.OverwriteConfirmed {
		return model.Job{}, &OutputExistsError{Path: target}
	} else if err != nil && !os.IsNotExist(err) {
		return model.Job{}, fmt.Errorf("inspect output path: %w", err)
	}
	m.mu.Lock()
	if owner, exists := m.outputs[targetKey]; exists {
		m.mu.Unlock()
		return model.Job{}, fmt.Errorf("output path is already reserved by job %s", owner)
	}
	m.mu.Unlock()

	// Probe using media.Probe's own bounded semaphore and short-lived cache
	// (decoupled from activeProcesses so Add never deadlocks while encodes run).
	infos := make([]media.MediaInfo, len(spec.Inputs))
	var inputSizeBytes int64
	for i, absoluteInput := range spec.Inputs {
		info, probeErr := media.Probe(lifeCtx, engine.FFprobePath(), absoluteInput)
		if probeErr != nil {
			return model.Job{}, fmt.Errorf("probe input %q: %w", absoluteInput, probeErr)
		}
		infos[i] = info
		if err := validateSpecForInput(spec, info); err != nil {
			return model.Job{}, fmt.Errorf("input %q: %w", absoluteInput, err)
		}
		size := info.SizeBytes
		if size <= 0 {
			if st, statErr := os.Stat(absoluteInput); statErr == nil && st.Size() > 0 {
				size = st.Size()
			}
		}
		if size > 0 {
			inputSizeBytes += size
		}
	}
	if spec.Mode == model.JobModeConcatenate {
		for i := 1; i < len(infos); i++ {
			if !sameLayout(spec, infos[0], infos[i]) {
				return model.Job{}, fmt.Errorf("concatenate input %q has a different stream layout", infos[i].Path)
			}
		}
	}
	prepared := ffmpeg.PrepareSpecForMedia(spec, infos)
	hasVideo := strings.TrimSpace(spec.Profile.VideoEncoder) != "" && prepared.HasVideoInput != nil && *prepared.HasVideoInput
	hasAudio := strings.TrimSpace(spec.Profile.AudioEncoder) != "" && prepared.HasAudioInput != nil && *prepared.HasAudioInput
	if !hasVideo && !hasAudio {
		return model.Job{}, errors.New("input has no matching video or audio streams for the selected profile")
	}
	id, err := newID()
	if err != nil {
		return model.Job{}, err
	}
	job := model.Job{
		ID:             id,
		Spec:           cloneJobSpec(spec),
		State:          model.JobQueued,
		InputSizeBytes: inputSizeBytes,
	}
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return model.Job{}, errManagerShutdown
	}
	if owner, exists := m.outputs[targetKey]; exists {
		m.mu.Unlock()
		return model.Job{}, fmt.Errorf("output path is already reserved by job %s", owner)
	}
	m.jobs[id] = job
	m.order = append(m.order, id)
	m.outputs[targetKey] = id
	m.enqueueJobEventLocked(job)
	shouldWake := m.started && !m.paused
	m.mu.Unlock()
	if shouldWake {
		m.signal()
	}
	return cloneJob(job), nil
}

func (m *Manager) StartQueue() error {
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return errManagerShutdown
	}
	m.paused = false
	if m.started {
		m.mu.Unlock()
		m.notifyWorkers()
		return nil
	}
	m.started = true
	m.workers.Add(runtime.NumCPU())
	m.mu.Unlock()
	for range runtime.NumCPU() {
		go func() {
			defer m.workers.Done()
			m.worker()
		}()
	}
	m.notifyWorkers()
	return nil
}

func (m *Manager) PauseQueue() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shutdown {
		return errManagerShutdown
	}
	m.paused = true
	return nil
}

func (m *Manager) QueueStatus() (started bool, paused bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.started, m.paused
}

func (m *Manager) RetryJob(jobID string) (model.Job, error) {
	return m.retryJobInternal(jobID, true, true)
}

func (m *Manager) RetryFailedJobs() (int, error) {
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return 0, errManagerShutdown
	}
	failedIDs := make([]string, 0)
	for _, id := range m.order {
		if job, ok := m.jobs[id]; ok && job.State == model.JobFailed {
			failedIDs = append(failedIDs, id)
		}
	}
	m.mu.Unlock()
	if len(failedIDs) == 0 {
		return 0, nil
	}

	retried := 0
	var firstErr error
	for _, id := range failedIDs {
		_, err := m.retryJobInternal(id, false, false)
		if err == nil {
			retried++
			continue
		}
		if errors.Is(err, errManagerShutdown) {
			return retried, err
		}
		if errors.Is(err, errJobNotFound) || errors.Is(err, errJobNotRetryable) {
			continue
		}
		if firstErr == nil {
			firstErr = err
		}
	}

	if retried > 0 {
		m.mu.Lock()
		shouldWake := !m.shutdown && m.started && !m.paused
		m.mu.Unlock()
		if shouldWake {
			m.notifyWorkers()
		}
		return retried, nil
	}
	if firstErr != nil {
		return 0, firstErr
	}
	return 0, nil
}

func (m *Manager) retryJobInternal(jobID string, allowCancelled bool, signalWorker bool) (model.Job, error) {
	canRetry := func(state model.JobState) bool {
		return state == model.JobFailed || (allowCancelled && state == model.JobCancelled)
	}

	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return model.Job{}, errManagerShutdown
	}
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return model.Job{}, errJobNotFound
	}
	if !canRetry(job.State) {
		m.mu.Unlock()
		return model.Job{}, errJobNotRetryable
	}
	target := job.Spec.OutputPath
	overwrite := job.Spec.OverwriteConfirmed
	inputs := append([]string(nil), job.Spec.Inputs...)
	m.mu.Unlock()

	if err := validateTarget(target, inputs); err != nil {
		return model.Job{}, err
	}
	if !overwrite {
		if _, err := os.Lstat(target); err == nil {
			return model.Job{}, &OutputExistsError{Path: target}
		} else if !os.IsNotExist(err) {
			return model.Job{}, fmt.Errorf("inspect output path: %w", err)
		}
	}
	targetKey, err := outputKey(target)
	if err != nil {
		return model.Job{}, fmt.Errorf("resolve output path: %w", err)
	}

	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return model.Job{}, errManagerShutdown
	}
	job, ok = m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return model.Job{}, errJobNotFound
	}
	if !canRetry(job.State) {
		m.mu.Unlock()
		return model.Job{}, errJobNotRetryable
	}
	if owner, exists := m.outputs[targetKey]; exists && owner != jobID {
		m.mu.Unlock()
		return model.Job{}, fmt.Errorf("output path is already reserved by job %s", owner)
	}
	job.State = model.JobQueued
	job.Error = ""
	job.Progress = model.Progress{}
	job.OutputSizeBytes = 0
	job.ElapsedMs = 0
	m.jobs[jobID] = job
	m.outputs[targetKey] = jobID
	m.enqueueJobEventLocked(job)
	shouldWake := signalWorker && m.started && !m.paused
	m.mu.Unlock()
	if shouldWake {
		m.signal()
	}
	return cloneJob(job), nil
}

func (m *Manager) Cancel(jobID string) error {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return errors.New("job not found")
	}
	if job.State == model.JobQueued {
		job.State = model.JobCancelled
		job.Error = ""
		m.jobs[jobID] = job
		delete(m.cancel, jobID)
		delete(m.contexts, jobID)
		m.releaseOutputLocked(jobID, job.Spec.OutputPath)
		m.enqueueJobEventLocked(job)
		m.mu.Unlock()
		return nil
	}
	cancel := m.cancel[jobID]
	if job.State != model.JobProbing && job.State != model.JobRunning || cancel == nil {
		m.mu.Unlock()
		return errors.New("job is not active")
	}
	m.mu.Unlock()
	cancel()
	return nil
}

func (m *Manager) CancelAll() error {
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return errors.New("job manager is shut down")
	}
	var cancels []context.CancelFunc
	for _, id := range m.order {
		job, ok := m.jobs[id]
		if !ok {
			continue
		}
		if job.State == model.JobQueued {
			job.State = model.JobCancelled
			job.Error = ""
			m.jobs[id] = job
			delete(m.cancel, id)
			delete(m.contexts, id)
			m.releaseOutputLocked(id, job.Spec.OutputPath)
			m.enqueueJobEventLocked(job)
			continue
		}
		if (job.State == model.JobProbing || job.State == model.JobRunning) && m.cancel[id] != nil {
			cancels = append(cancels, m.cancel[id])
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return nil
}

func (m *Manager) ClearFinished() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := 0
	remaining := m.order[:0]
	for _, id := range m.order {
		job, ok := m.jobs[id]
		if !ok {
			continue
		}
		if isTerminalState(job.State) {
			delete(m.jobs, id)
			delete(m.cancel, id)
			delete(m.contexts, id)
			m.releaseOutputLocked(id, job.Spec.OutputPath)
			removed++
			continue
		}
		remaining = append(remaining, id)
	}
	m.order = remaining
	return removed
}

func (m *Manager) RemoveJob(jobID string) error {
	m.mu.Lock()
	job, ok := m.jobs[jobID]
	if !ok {
		m.mu.Unlock()
		return errors.New("job not found")
	}
	if job.State == model.JobProbing || job.State == model.JobRunning {
		m.mu.Unlock()
		return errors.New("active job must be cancelled before removal")
	}
	delete(m.jobs, jobID)
	for i, id := range m.order {
		if id == jobID {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	delete(m.cancel, jobID)
	delete(m.contexts, jobID)
	m.releaseOutputLocked(jobID, job.Spec.OutputPath)
	m.mu.Unlock()
	return nil
}

func (m *Manager) GetJobs() []model.Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs := make([]model.Job, 0, len(m.order))
	for _, id := range m.order {
		if job, ok := m.jobs[id]; ok {
			jobs = append(jobs, cloneJob(job))
		}
	}
	return jobs
}

func (m *Manager) worker() {
	for {
		select {
		case <-m.lifeCtx.Done():
			return
		case <-m.wake:
		}
		job, ok := m.nextQueued()
		if !ok {
			continue
		}
		m.process(job)
		m.mu.Lock()
		m.activeJobs--
		shouldWake := !m.paused && !m.shutdown
		m.mu.Unlock()
		if shouldWake {
			m.signal()
		}
	}
}

func (m *Manager) nextQueued() (model.Job, bool) {
	m.mu.Lock()
	if m.shutdown || m.paused || !m.started || m.activeJobs >= m.maxConcurrent {
		m.mu.Unlock()
		return model.Job{}, false
	}
	for _, id := range m.order {
		job, ok := m.jobs[id]
		if !ok || job.State != model.JobQueued {
			continue
		}
		job.State = model.JobProbing
		ctx, cancel := context.WithCancel(m.lifeCtx)
		m.contexts[id] = ctx
		m.cancel[id] = cancel
		m.jobs[id] = job
		m.activeJobs++
		m.enqueueJobEventLocked(job)
		m.mu.Unlock()
		return cloneJob(job), true
	}
	m.mu.Unlock()
	return model.Job{}, false
}

func (m *Manager) process(job model.Job) {
	m.mu.Lock()
	ctx := m.contexts[job.ID]
	engine := m.engine
	m.mu.Unlock()
	if ctx == nil || engine == nil {
		m.finish(job.ID, errors.New("job context is missing"), time.Time{})
		return
	}
	if err := ctx.Err(); err != nil {
		m.finish(job.ID, err, time.Time{})
		return
	}
	var totalDuration time.Duration
	infos := make([]media.MediaInfo, len(job.Spec.Inputs))
	for i, input := range job.Spec.Inputs {
		info, err := media.Probe(ctx, engine.FFprobePath(), input)
		if err != nil {
			m.finish(job.ID, err, time.Time{})
			return
		}
		if err := validateSpecForInput(job.Spec, info); err != nil {
			m.finish(job.ID, err, time.Time{})
			return
		}
		infos[i] = info
		totalDuration += time.Duration(info.DurationSeconds * float64(time.Second))
	}
	if job.Spec.Mode == model.JobModeConcatenate {
		for i := 1; i < len(infos); i++ {
			if !sameLayout(job.Spec, infos[0], infos[i]) {
				m.finish(job.ID, fmt.Errorf("concatenate input %q has a different stream layout", infos[i].Path), time.Time{})
				return
			}
		}
	}
	temp, err := tempOutput(job.Spec.OutputPath)
	if err != nil {
		m.finish(job.ID, err, time.Time{})
		return
	}
	defer os.Remove(temp)
	spec := ffmpeg.PrepareSpecForMedia(job.Spec, infos)
	spec.OutputPath = temp
	args, err := ffmpeg.BuildArgs(spec)
	if err != nil {
		m.finish(job.ID, err, time.Time{})
		return
	}
	duration := totalDuration
	if job.Spec.TrimEnd > 0 {
		duration = (job.Spec.TrimEnd - job.Spec.TrimStart) * time.Duration(len(job.Spec.Inputs))
	} else if job.Spec.TrimStart > 0 {
		duration -= job.Spec.TrimStart * time.Duration(len(job.Spec.Inputs))
	}
	if duration < 0 {
		duration = 0
	}
	if err := ctx.Err(); err != nil {
		m.finish(job.ID, err, time.Time{})
		return
	}
	if err := m.acquireProcess(ctx); err != nil {
		m.finish(job.ID, err, time.Time{})
		return
	}
	if err := ctx.Err(); err != nil {
		m.releaseProcess()
		m.finish(job.ID, err, time.Time{})
		return
	}
	if !m.setState(job.ID, model.JobRunning, "") {
		m.releaseProcess()
		return
	}
	startedAt := time.Now()

	var (
		lastEmit     time.Time
		lastProgress model.Progress
		hasProgress  bool
		emittedLast  bool
	)
	emitProgress := func(p model.Progress) {
		m.mu.Lock()
		current, ok := m.jobs[job.ID]
		if ok && current.State == model.JobRunning {
			current.Progress = p
			m.jobs[job.ID] = current
		}
		m.mu.Unlock()
		if ok && current.State == model.JobRunning && m.onProgress != nil {
			m.onProgress(job.ID, p)
		}
	}

	err = engine.Run(ctx, args, func(progress model.Progress) {
		progress.TotalDuration = duration
		lastProgress = progress
		hasProgress = true
		now := time.Now()
		isEnd := duration > 0 && progress.OutTime >= duration
		if lastEmit.IsZero() || isEnd || now.Sub(lastEmit) >= progressEmitInterval {
			lastEmit = now
			emittedLast = true
			emitProgress(progress)
		} else {
			emittedLast = false
		}
	})
	m.releaseProcess()
	if err != nil {
		m.finish(job.ID, err, startedAt)
		return
	}
	if hasProgress && !emittedLast {
		emitProgress(lastProgress)
	}
	if err := m.commitOutput(job.ID, ctx, temp, job.Spec.OutputPath, job.Spec.OverwriteConfirmed, startedAt); err != nil {
		m.finish(job.ID, err, startedAt)
	}
}

func (m *Manager) commitOutput(id string, ctx context.Context, temp, target string, overwrite bool, startedAt time.Time) error {
	m.mu.Lock()
	job, ok := m.jobs[id]
	if !ok || job.State != model.JobRunning {
		m.mu.Unlock()
		return errors.New("job is no longer running")
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return err
	}
	m.mu.Unlock()

	if err := replaceOutput(temp, target, overwrite); err != nil {
		return err
	}

	var outputSizeBytes int64
	if st, statErr := os.Stat(target); statErr == nil && st.Size() > 0 {
		outputSizeBytes = st.Size()
	}

	m.mu.Lock()
	job, ok = m.jobs[id]
	if !ok || isTerminalState(job.State) {
		cancel := m.cancel[id]
		delete(m.cancel, id)
		delete(m.contexts, id)
		m.releaseOutputLocked(id, target)
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return nil
	}
	job.State, job.Error = model.JobCompleted, ""
	job.OutputSizeBytes = outputSizeBytes
	job.ElapsedMs = elapsedMillis(startedAt)
	m.jobs[id] = job
	cancel := m.cancel[id]
	delete(m.cancel, id)
	delete(m.contexts, id)
	m.releaseOutputLocked(id, job.Spec.OutputPath)
	seq := m.enqueueJobEventLocked(job)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.waitEventDelivered(seq)
	return nil
}

func (m *Manager) setState(id string, state model.JobState, message string) bool {
	m.mu.Lock()
	job, ok := m.jobs[id]
	if !ok || isTerminalState(job.State) {
		m.mu.Unlock()
		return false
	}
	job.State, job.Error = state, message
	m.jobs[id] = job
	m.enqueueJobEventLocked(job)
	m.mu.Unlock()
	return true
}

func (m *Manager) finish(id string, err error, startedAt time.Time) {
	m.mu.Lock()
	job, ok := m.jobs[id]
	if !ok {
		cancel := m.cancel[id]
		delete(m.cancel, id)
		delete(m.contexts, id)
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	if isTerminalState(job.State) {
		cancel := m.cancel[id]
		delete(m.cancel, id)
		delete(m.contexts, id)
		m.releaseOutputLocked(id, job.Spec.OutputPath)
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return
	}
	if err == nil {
		job.State, job.Error = model.JobCompleted, ""
	} else if errors.Is(err, context.Canceled) {
		job.State, job.Error = model.JobCancelled, ""
	} else {
		job.State, job.Error = model.JobFailed, err.Error()
	}
	if !startedAt.IsZero() {
		job.ElapsedMs = elapsedMillis(startedAt)
	}
	m.jobs[id] = job
	cancel := m.cancel[id]
	delete(m.cancel, id)
	delete(m.contexts, id)
	m.releaseOutputLocked(id, job.Spec.OutputPath)
	seq := m.enqueueJobEventLocked(job)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.waitEventDelivered(seq)
}

func (m *Manager) enqueueJobEventLocked(job model.Job) uint64 {
	if m.onJob == nil {
		return 0
	}
	m.eventMu.Lock()
	if m.eventClosed {
		m.eventMu.Unlock()
		return 0
	}
	if !m.eventStarted {
		m.eventStarted = true
		go m.runEventDispatcher()
	}
	m.eventSeq++
	seq := m.eventSeq
	m.eventQueue = append(m.eventQueue, cloneJob(job))
	select {
	case m.eventSignal <- struct{}{}:
	default:
	}
	m.eventMu.Unlock()
	return seq
}

func (m *Manager) runEventDispatcher() {
	defer close(m.eventDone)
	for {
		m.eventMu.Lock()
		for len(m.eventQueue) == 0 && !m.eventClosed {
			m.eventMu.Unlock()
			<-m.eventSignal
			m.eventMu.Lock()
		}
		if len(m.eventQueue) == 0 && m.eventClosed {
			m.eventCond.Broadcast()
			m.eventMu.Unlock()
			return
		}
		batch := m.eventQueue
		m.eventQueue = nil
		m.eventMu.Unlock()

		for _, job := range batch {
			m.onJob(job)
			m.eventMu.Lock()
			m.eventDelivered++
			m.eventCond.Broadcast()
			m.eventMu.Unlock()
		}
	}
}

func (m *Manager) waitEventDelivered(seq uint64) {
	if seq == 0 {
		return
	}
	m.eventMu.Lock()
	for m.eventDelivered < seq && !(m.eventClosed && len(m.eventQueue) == 0) {
		m.eventCond.Wait()
	}
	m.eventMu.Unlock()
}

func (m *Manager) closeEventDispatcher() {
	m.eventMu.Lock()
	started := m.eventStarted
	m.eventClosed = true
	select {
	case m.eventSignal <- struct{}{}:
	default:
	}
	m.eventCond.Broadcast()
	m.eventMu.Unlock()
	if started {
		<-m.eventDone
	}
}

func (m *Manager) releaseOutputLocked(id, outputPath string) {
	if key, err := outputKey(outputPath); err == nil && m.outputs[key] == id {
		delete(m.outputs, key)
	}
}

func (m *Manager) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) notifyWorkers() {
	for range runtime.NumCPU() {
		m.signal()
	}
}

func elapsedMillis(startedAt time.Time) int64 {
	if startedAt.IsZero() {
		return 0
	}
	ms := time.Since(startedAt).Milliseconds()
	if ms < 1 {
		return 1
	}
	return ms
}

func (m *Manager) acquireProcess(ctx context.Context) error {
	for {
		m.mu.Lock()
		if m.shutdown || ctx.Err() != nil {
			m.mu.Unlock()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("job manager is shut down")
		}
		if m.activeProcesses < m.maxConcurrent {
			m.activeProcesses++
			m.mu.Unlock()
			return nil
		}
		changed := m.processChanged
		m.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *Manager) releaseProcess() {
	m.mu.Lock()
	m.activeProcesses--
	m.wakeProcessWaitersLocked()
	m.mu.Unlock()
}

func (m *Manager) wakeProcessWaitersLocked() {
	close(m.processChanged)
	m.processChanged = make(chan struct{})
}

func isTerminalState(state model.JobState) bool {
	return state == model.JobCompleted || state == model.JobFailed || state == model.JobCancelled
}

func validateTarget(target string, inputs []string) error {
	info, err := os.Stat(filepath.Dir(target))
	if err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("output parent is not a directory")
	}
	base := strings.TrimSpace(filepath.Base(target))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return errors.New("output path must name a file")
	}
	if targetStat, err := os.Stat(target); err == nil {
		if targetStat.IsDir() {
			return errors.New("output path cannot be a directory")
		}
		for _, input := range inputs {
			if inputStat, inErr := os.Stat(input); inErr == nil && os.SameFile(targetStat, inputStat) {
				return errors.New("output path cannot be the same as an input file")
			}
		}
	}
	if lstat, err := os.Lstat(target); err == nil && lstat.IsDir() {
		return errors.New("output path cannot be a directory")
	}
	targetKey, keyErr := outputKey(target)
	if keyErr == nil {
		for _, input := range inputs {
			if inKey, err := outputKey(input); err == nil && inKey == targetKey {
				return errors.New("output path cannot be the same as an input file")
			}
		}
	}
	return nil
}

func validateSpecForInput(spec model.JobSpec, info media.MediaInfo) error {
	if info.DurationSeconds > 0 && (spec.TrimStart.Seconds() >= info.DurationSeconds || spec.TrimEnd > 0 && spec.TrimEnd.Seconds() > info.DurationSeconds) {
		return errors.New("trim interval exceeds input duration")
	}
	var selectedVideo *media.StreamInfo
	for i := range info.Streams {
		stream := &info.Streams[i]
		if stream.Type == "video" && (spec.VideoStream == nil || stream.Index == *spec.VideoStream) {
			selectedVideo = stream
			break
		}
	}
	if spec.VideoStream != nil && selectedVideo == nil {
		return errors.New("selected video stream does not exist")
	}
	if spec.Crop != nil {
		if selectedVideo == nil {
			return errors.New("crop requires a selected video stream")
		}
		if spec.Crop.X > selectedVideo.Width || spec.Crop.Width > selectedVideo.Width-spec.Crop.X ||
			spec.Crop.Y > selectedVideo.Height || spec.Crop.Height > selectedVideo.Height-spec.Crop.Y {
			return errors.New("crop rectangle exceeds input dimensions")
		}
	}
	for _, index := range spec.AudioStreams {
		found := false
		for _, stream := range info.Streams {
			if stream.Index == index && stream.Type == "audio" {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("selected audio stream %d does not exist", index)
		}
	}
	if spec.SubtitleMode == model.SubtitleModeNone {
		return nil
	}
	var subtitle *media.StreamInfo
	for i := range info.Streams {
		stream := &info.Streams[i]
		if stream.Index == *spec.SubtitleStream && stream.Type == "subtitle" {
			subtitle = stream
			break
		}
	}
	if subtitle == nil {
		return errors.New("selected subtitle stream does not exist")
	}
	codec, container := strings.ToLower(subtitle.Codec), strings.ToLower(spec.Profile.Container)
	if spec.SubtitleMode == model.SubtitleModeBurn {
		if strings.TrimSpace(spec.Profile.VideoEncoder) == "" || selectedVideo == nil {
			return errors.New("subtitle burn-in requires a video stream and video encoder")
		}
		switch codec {
		case "ass", "ssa", "subrip", "srt", "webvtt", "mov_text":
			return nil
		default:
			return fmt.Errorf("subtitle codec %q cannot be burned in", subtitle.Codec)
		}
	}
	if !subtitleCopyCompatible(container, codec) {
		return fmt.Errorf("subtitle codec %q cannot be copied into %s", subtitle.Codec, spec.Profile.Container)
	}
	return nil
}

func subtitleCopyCompatible(container, codec string) bool {
	switch container {
	case "mp4", "mov":
		return codec == "mov_text"
	case "webm":
		return codec == "webvtt"
	case "matroska", "mkv":
		switch codec {
		case "ass", "ssa", "subrip", "srt", "webvtt", "mov_text", "dvd_subtitle", "hdmv_pgs_subtitle":
			return true
		}
	}
	return false
}

// sameLayout compares only the selected video and audio streams needed for
// concatenation, ignoring unselected cover art, subtitle, and data tracks,
// and allowing different source codecs because the concat filter re-encodes.
func sameLayout(spec model.JobSpec, a, b media.MediaInfo) bool {
	if strings.TrimSpace(spec.Profile.VideoEncoder) != "" {
		vA := selectedVideoStream(spec, a)
		vB := selectedVideoStream(spec, b)
		if (vA == nil) != (vB == nil) {
			return false
		}
		if vA != nil && spec.Width == 0 && spec.Height == 0 && spec.Crop == nil {
			if vA.Width != vB.Width || vA.Height != vB.Height {
				return false
			}
		}
	}
	if strings.TrimSpace(spec.Profile.AudioEncoder) != "" {
		aA := selectedAudioStreams(spec, a)
		aB := selectedAudioStreams(spec, b)
		if len(aA) != len(aB) {
			return false
		}
	}
	return true
}

func selectedVideoStream(spec model.JobSpec, info media.MediaInfo) *media.StreamInfo {
	for i := range info.Streams {
		stream := &info.Streams[i]
		if stream.Type != "video" {
			continue
		}
		if spec.VideoStream == nil || stream.Index == *spec.VideoStream {
			return stream
		}
	}
	return nil
}

func selectedAudioStreams(spec model.JobSpec, info media.MediaInfo) []media.StreamInfo {
	if len(spec.AudioStreams) > 0 {
		out := make([]media.StreamInfo, 0, len(spec.AudioStreams))
		for _, idx := range spec.AudioStreams {
			for _, stream := range info.Streams {
				if stream.Type == "audio" && stream.Index == idx {
					out = append(out, stream)
					break
				}
			}
		}
		return out
	}
	for _, stream := range info.Streams {
		if stream.Type == "audio" {
			return []media.StreamInfo{stream}
		}
	}
	return nil
}

func tempOutput(target string) (string, error) {
	dir := filepath.Dir(target)
	ext := filepath.Ext(filepath.Base(target))
	if strings.ContainsAny(ext, "*?/\\") || len(ext) > 16 {
		ext = ""
	}
	file, err := os.CreateTemp(dir, ".convertgo-*.tmp"+ext)
	if err != nil {
		return "", fmt.Errorf("create temporary output: %w", err)
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		os.Remove(name)
		return "", err
	}
	if err := os.Remove(name); err != nil {
		return "", err
	}
	return name, nil
}

func replaceOutput(temp, target string, overwrite bool) error {
	if info, err := os.Lstat(target); err == nil {
		if info.IsDir() {
			return errors.New("output path cannot be a directory")
		}
		if !overwrite {
			return &OutputExistsError{Path: target}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if runtime.GOOS != "windows" {
		if err := os.Rename(temp, target); err != nil {
			return fmt.Errorf("replace output: %w", err)
		}
		return nil
	}
	backup := ""
	if _, err := os.Lstat(target); err == nil {
		token, err := shortToken()
		if err != nil {
			return fmt.Errorf("preserve existing output: %w", err)
		}
		backup = filepath.Join(filepath.Dir(target), ".convertgo-bak-"+token)
		if err := os.Rename(target, backup); err != nil {
			return fmt.Errorf("preserve existing output: %w", err)
		}
	}
	if err := os.Rename(temp, target); err != nil {
		if backup != "" {
			if restoreErr := os.Rename(backup, target); restoreErr != nil {
				return fmt.Errorf("replace output failed: %w (restore existing output failed: %v)", err, restoreErr)
			}
		}
		return fmt.Errorf("replace output: %w", err)
	}
	if backup != "" {
		// The new output is already installed at target; treat backup cleanup
		// failures (e.g. Windows Defender / Explorer locks) as non-fatal.
		_ = os.Remove(backup)
	}
	return nil
}

func outputKey(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	key := filepath.Clean(abs)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		key = strings.ToLower(key)
	}
	return key, nil
}

func newID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate job ID: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func shortToken() (string, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func cloneJob(job model.Job) model.Job {
	job.Spec = cloneJobSpec(job.Spec)
	return job
}

func cloneJobSpec(spec model.JobSpec) model.JobSpec {
	if spec.Inputs != nil {
		inputs := make([]string, len(spec.Inputs))
		copy(inputs, spec.Inputs)
		spec.Inputs = inputs
	}
	if spec.AudioStreams != nil {
		audio := make([]int, len(spec.AudioStreams))
		copy(audio, spec.AudioStreams)
		spec.AudioStreams = audio
	}
	if spec.VideoStream != nil {
		v := *spec.VideoStream
		spec.VideoStream = &v
	}
	if spec.SubtitleStream != nil {
		s := *spec.SubtitleStream
		spec.SubtitleStream = &s
	}
	if spec.SubtitleOrdinal != nil {
		o := *spec.SubtitleOrdinal
		spec.SubtitleOrdinal = &o
	}
	if spec.HasVideoInput != nil {
		v := *spec.HasVideoInput
		spec.HasVideoInput = &v
	}
	if spec.HasAudioInput != nil {
		a := *spec.HasAudioInput
		spec.HasAudioInput = &a
	}
	if spec.Crop != nil {
		c := *spec.Crop
		spec.Crop = &c
	}
	spec.EncoderOptions = cloneStringMap(spec.EncoderOptions)
	spec.Profile.VideoOptions = cloneStringMap(spec.Profile.VideoOptions)
	spec.Profile.AudioOptions = cloneStringMap(spec.Profile.AudioOptions)
	return spec
}

func cloneStringMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
