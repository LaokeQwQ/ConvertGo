package jobs

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ConvertGo/internal/config"
	"ConvertGo/internal/ffmpeg"
	"ConvertGo/internal/media"
	"ConvertGo/internal/model"
)

func TestAddRequiresOverwriteConfirmation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	output := filepath.Join(dir, "existing.mp4")
	if err := os.WriteFile(output, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := executable(t, "#!/bin/sh\nprintf '{\"format\":{\"format_name\":\"mp4\",\"duration\":\"1\"},\"streams\":[{\"index\":0,\"codec_type\":\"video\",\"codec_name\":\"h264\",\"width\":320,\"height\":180}]}\n'\n")
	manager, err := NewManager(ffmpeg.NewEngine("/not-used", probe), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := jobSpec(filepath.Join(dir, "input.mp4"), output)
	if err := os.WriteFile(spec.Inputs[0], []byte("input"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = manager.Add(spec)
	if err == nil || !strings.HasPrefix(err.Error(), "OUTPUT_EXISTS:") {
		t.Fatalf("Add conflict error = %v, want OUTPUT_EXISTS prefix", err)
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "old" {
		t.Fatalf("existing output changed after conflict: %q, %v", data, err)
	}
}

func TestQueueTransitionsAndAtomicOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "input.mp4")
	output := filepath.Join(dir, "done.mp4")
	if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := probeHelper(t)
	engine := ffmpeg.NewEngine(successHelper(t), probe)
	var mu sync.Mutex
	var states []model.JobState
	manager, err := NewManager(engine, 1, func(job model.Job) {
		mu.Lock()
		states = append(states, job.State)
		mu.Unlock()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := manager.Add(jobSpec(input, output))
	if err != nil {
		t.Fatal(err)
	}
	if job.State != model.JobQueued {
		t.Fatalf("initial state = %q", job.State)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, job.ID, model.JobCompleted)
	manager.Shutdown()
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "encoded" {
		t.Fatalf("output = %q, %v", data, err)
	}
	mu.Lock()
	defer mu.Unlock()
	seen := map[model.JobState]bool{}
	for _, state := range states {
		seen[state] = true
	}
	for _, state := range []model.JobState{model.JobQueued, model.JobProbing, model.JobRunning, model.JobCompleted} {
		if !seen[state] {
			t.Errorf("state %q was not emitted; observed %v", state, states)
		}
	}
}

func TestCancelRemovesPartialOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input, output := filepath.Join(dir, "input.mp4"), filepath.Join(dir, "cancelled.mp4")
	if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ffmpeg.NewEngine(partialSleepHelper(t), probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := manager.Add(jobSpec(input, output))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	waitForState(t, manager, job.ID, model.JobRunning)
	if err := manager.Cancel(job.ID); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, job.ID, model.JobCancelled)
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("cancelled target exists: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp") {
			t.Errorf("partial temp output remains: %s", entry.Name())
		}
	}
}

func TestQueueCapsConcurrentProcesses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	probe := probeHelper(t)
	counter := filepath.Join(dir, "active")
	maximum := filepath.Join(dir, "maximum")
	lock := filepath.Join(dir, "lock")
	engine := ffmpeg.NewEngine(concurrencyHelper(t, counter, maximum, lock, "0.1"), probe)
	manager, err := NewManager(engine, 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		input := filepath.Join(dir, fmt.Sprintf("input-%d.mp4", i))
		if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Add(jobSpec(input, filepath.Join(dir, fmt.Sprintf("output-%d.mp4", i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	waitForAll(t, manager, 3, model.JobCompleted)
	data, err := os.ReadFile(maximum)
	if err != nil || strings.TrimSpace(string(data)) != "1" {
		t.Fatalf("maximum concurrent FFmpeg processes = %q, %v, want 1", data, err)
	}
}

func TestSetMaxConcurrentWhileQueued(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	if runtime.NumCPU() < 2 {
		t.Skip("requires at least two logical CPUs")
	}
	dir := t.TempDir()
	counter, maximum, lock := filepath.Join(dir, "active"), filepath.Join(dir, "maximum"), filepath.Join(dir, "lock")
	manager, err := NewManager(ffmpeg.NewEngine(concurrencyHelper(t, counter, maximum, lock, "0.2"), probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		input := filepath.Join(dir, fmt.Sprintf("input-%d.mp4", i))
		if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Add(jobSpec(input, filepath.Join(dir, fmt.Sprintf("output-%d.mp4", i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.SetMaxConcurrent(2); err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	waitForAll(t, manager, 3, model.JobCompleted)
	data, err := os.ReadFile(maximum)
	if err != nil || strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("max concurrency after increase = %q, %v, want 2", data, err)
	}
}

func TestSetMaxConcurrentWhileActiveDefersQueuedJobs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	if runtime.NumCPU() < 2 {
		t.Skip("requires at least two logical CPUs")
	}
	dir := t.TempDir()
	counter, maximum, lock := filepath.Join(dir, "active"), filepath.Join(dir, "maximum"), filepath.Join(dir, "lock")
	manager, err := NewManager(ffmpeg.NewEngine(concurrencyHelper(t, counter, maximum, lock, "0.7"), probeHelper(t)), 2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		input := filepath.Join(dir, fmt.Sprintf("input-%d.mp4", i))
		if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Add(jobSpec(input, filepath.Join(dir, fmt.Sprintf("output-%d.mp4", i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	waitForRunningCount(t, manager, 2)
	if err := manager.SetMaxConcurrent(1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	queued, running := countStates(manager, model.JobQueued), countStates(manager, model.JobRunning)
	if queued != 1 || running != 2 {
		t.Fatalf("after lowering cap with two active jobs: queued=%d running=%d, jobs=%+v", queued, running, manager.GetJobs())
	}
	waitForAll(t, manager, 3, model.JobCompleted)
}

func TestSetEngineRetainsQueuedJobsAndRejectsActiveTransition(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input, output := filepath.Join(dir, "input.mp4"), filepath.Join(dir, "output.mp4")
	if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ffmpeg.NewEngine(partialSleepHelper(t), probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	job, err := manager.Add(jobSpec(input, output))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetEngine(ffmpeg.NewEngine("replacement", "replacement-probe")); err != nil {
		t.Fatal(err)
	}
	if jobs := manager.GetJobs(); len(jobs) != 1 || jobs[0].ID != job.ID {
		t.Fatalf("queued jobs not retained after engine change: %+v", jobs)
	}
	if err := manager.SetEngine(ffmpeg.NewEngine("second", "second-probe")); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetEngine(nil); err == nil {
		t.Fatal("nil engine accepted")
	}
	if err := manager.SetEngine(ffmpeg.NewEngine(partialSleepHelper(t), probeHelper(t))); err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, job.ID, model.JobRunning)
	if err := manager.SetEngine(ffmpeg.NewEngine("new", "new-probe")); err == nil {
		t.Fatal("engine changed while a process was running")
	}
	manager.Shutdown()
	waitForState(t, manager, job.ID, model.JobCancelled)
}

func jobSpec(input, output string) model.JobSpec {
	return model.JobSpec{Mode: model.JobModeIndividual, Inputs: []string{input}, OutputPath: output, Profile: config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264"}}
}

func probeHelper(t *testing.T) string {
	t.Helper()
	return executable(t, "#!/bin/sh\nprintf '{\"format\":{\"format_name\":\"mp4\",\"duration\":\"1\"},\"streams\":[{\"index\":0,\"codec_type\":\"video\",\"codec_name\":\"h264\",\"width\":320,\"height\":180}]}'\n")
}

func successHelper(t *testing.T) string {
	t.Helper()
	return executable(t, "#!/bin/sh\nfor arg do output=$arg; done\nprintf encoded > \"$output\"\nprintf 'frame=1\\nout_time=00:00:01.000000\\nprogress=end\\n'\n")
}

func partialSleepHelper(t *testing.T) string {
	t.Helper()
	return executable(t, "#!/bin/sh\nfor arg do output=$arg; done\nprintf partial > \"$output\"\nexec sleep 10\n")
}

func concurrencyHelper(t *testing.T, counter, maximum, lock, delay string) string {
	t.Helper()
	script := "#!/bin/sh\nwhile ! mkdir '" + lock + "' 2>/dev/null; do sleep 0.01; done\nactive=$(cat '" + counter + "' 2>/dev/null || echo 0)\nactive=$((active+1))\necho $active > '" + counter + "'\nmax=$(cat '" + maximum + "' 2>/dev/null || echo 0)\nif [ $active -gt $max ]; then echo $active > '" + maximum + "'; fi\nrmdir '" + lock + "'\nsleep " + delay + "\nwhile ! mkdir '" + lock + "' 2>/dev/null; do sleep 0.01; done\nactive=$(cat '" + counter + "')\necho $((active-1)) > '" + counter + "'\nrmdir '" + lock + "'\nfor arg do output=$arg; done\nprintf encoded > \"$output\"\n"
	return executable(t, script)
}

func executable(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "helper")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitForState(t *testing.T, manager *Manager, id string, state model.JobState) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		for _, job := range manager.GetJobs() {
			if job.ID == id && job.State == state {
				return
			}
		}
		select {
		case <-deadline:
			t.Fatalf("job %s did not reach %q: %+v", id, state, manager.GetJobs())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func countStates(manager *Manager, state model.JobState) int {
	count := 0
	for _, job := range manager.GetJobs() {
		if job.State == state {
			count++
		}
	}
	return count
}

func waitForRunningCount(t *testing.T, manager *Manager, count int) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for countStates(manager, model.JobRunning) < count {
		select {
		case <-deadline:
			t.Fatalf("only %d jobs reached running: %+v", countStates(manager, model.JobRunning), manager.GetJobs())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func waitForAll(t *testing.T, manager *Manager, count int, state model.JobState) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		jobs := manager.GetJobs()
		if len(jobs) == count {
			all := true
			for _, job := range jobs {
				all = all && job.State == state
			}
			if all {
				return
			}
		}
		select {
		case <-deadline:
			t.Fatalf("jobs did not reach %q: %+v", state, jobs)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestAddWhileJobRunningDoesNotDeadlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input1 := filepath.Join(dir, "in1.mp4")
	input2 := filepath.Join(dir, "in2.mp4")
	for _, p := range []string{input1, input2} {
		if err := os.WriteFile(p, []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := NewManager(ffmpeg.NewEngine(partialSleepHelper(t), probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	job1, err := manager.Add(jobSpec(input1, filepath.Join(dir, "out1.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	waitForState(t, manager, job1.ID, model.JobRunning)
	if !manager.HasActive() {
		t.Fatal("HasActive() = false while job is running")
	}

	// Adding a second job while the sole encode slot is busy MUST return immediately without deadlocking.
	done := make(chan error, 1)
	go func() {
		_, err := manager.Add(jobSpec(input2, filepath.Join(dir, "out2.mp4")))
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Add while busy failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Add deadlocked while maxConcurrent=1 encode was running")
	}
}

func TestOutputReservationReleasedOnTerminalStatesAndIdempotentStartQueue(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "in.mp4")
	output := filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := probeHelper(t)

	// 1. Cancelled queued job releases output reservation immediately.
	manager, err := NewManager(ffmpeg.NewEngine(successHelper(t), probe), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	j1, err := manager.Add(jobSpec(input, output))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Cancel(j1.ID); err != nil {
		t.Fatal(err)
	}
	// Re-adding to same output path WITHOUT removing j1 must succeed!
	j2, err := manager.Add(jobSpec(input, output))
	if err != nil {
		t.Fatalf("output reservation not released after cancel: %v", err)
	}

	// Idempotent StartQueue: calling twice must succeed.
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatalf("second StartQueue() returned error: %v", err)
	}
	defer manager.Shutdown()
	waitForState(t, manager, j2.ID, model.JobCompleted)

	// 2. Completed job releases output reservation (re-add with OverwriteConfirmed=true succeeds without removing j2).
	spec3 := jobSpec(input, output)
	spec3.OverwriteConfirmed = true
	j3, err := manager.Add(spec3)
	if err != nil {
		t.Fatalf("output reservation not released after completion: %v", err)
	}
	waitForState(t, manager, j3.ID, model.JobCompleted)

	// 3. Failed job releases output reservation.
	failScript := executable(t, "#!/bin/sh\necho 'encoder boom' >&2\nexit 1\n")
	failMgr, err := NewManager(ffmpeg.NewEngine(failScript, probe), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer failMgr.Shutdown()
	failOut := filepath.Join(dir, "fail.mp4")
	jf, err := failMgr.Add(jobSpec(input, failOut))
	if err != nil {
		t.Fatal(err)
	}
	if err := failMgr.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, failMgr, jf.ID, model.JobFailed)
	if _, err := failMgr.Add(jobSpec(input, failOut)); err != nil {
		t.Fatalf("output reservation not released after failure: %v", err)
	}
}

func TestRetryJobCancelAllAndClearFinished(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "in.mp4")
	if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	probe := probeHelper(t)

	// Script fails on first run, succeeds on second run.
	marker := filepath.Join(dir, "ran-once")
	flaky := executable(t, "#!/bin/sh\nif [ ! -f '"+marker+"' ]; then\n  touch '"+marker+"'\n  echo 'transient error' >&2\n  exit 1\nfi\nfor arg do output=$arg; done\nprintf retried > \"$output\"\nprintf 'frame=1\\nout_time=00:00:01.000000\\nprogress=end\\n'\n")
	manager, err := NewManager(ffmpeg.NewEngine(flaky, probe), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	out1 := filepath.Join(dir, "retry.mp4")
	j1, err := manager.Add(jobSpec(input, out1))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, j1.ID, model.JobFailed)

	retried, err := manager.RetryJob(j1.ID)
	if err != nil {
		t.Fatalf("RetryJob failed: %v", err)
	}
	if retried.State != model.JobQueued || retried.Error != "" {
		t.Fatalf("retried job state=%q err=%q", retried.State, retried.Error)
	}
	waitForState(t, manager, j1.ID, model.JobCompleted)
	// Completed job cannot be retried.
	if _, err := manager.RetryJob(j1.ID); err == nil {
		t.Fatal("completed job was allowed to retry")
	}

	// CancelAll cancels both running and queued jobs.
	slowMgr, err := NewManager(ffmpeg.NewEngine(partialSleepHelper(t), probe), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer slowMgr.Shutdown()
	a, err := slowMgr.Add(jobSpec(input, filepath.Join(dir, "a.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := slowMgr.Add(jobSpec(input, filepath.Join(dir, "b.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	if err := slowMgr.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, slowMgr, a.ID, model.JobRunning)
	if err := slowMgr.CancelAll(); err != nil {
		t.Fatalf("CancelAll failed: %v", err)
	}
	waitForState(t, slowMgr, a.ID, model.JobCancelled)
	waitForState(t, slowMgr, b.ID, model.JobCancelled)

	// ClearFinished removes all cancelled jobs.
	removed := slowMgr.ClearFinished()
	if removed != 2 {
		t.Fatalf("ClearFinished() = %d, want 2", removed)
	}
	if len(slowMgr.GetJobs()) != 0 {
		t.Fatalf("jobs remaining after ClearFinished: %+v", slowMgr.GetJobs())
	}
	if slowMgr.HasActive() {
		t.Fatal("HasActive() = true after all jobs cancelled & cleared")
	}
}

func TestOrderedJobEventsNeverDeliverQueuedAfterRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	probe := probeHelper(t)

	var mu sync.Mutex
	history := make(map[string][]model.JobState)
	manager, err := NewManager(ffmpeg.NewEngine(successHelper(t), probe), min(2, runtime.NumCPU()), func(job model.Job) {
		mu.Lock()
		history[job.ID] = append(history[job.ID], job.State)
		mu.Unlock()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}

	const count = 12
	for i := 0; i < count; i++ {
		in := filepath.Join(dir, fmt.Sprintf("in-%d.mp4", i))
		out := filepath.Join(dir, fmt.Sprintf("out-%d.mp4", i))
		if err := os.WriteFile(in, []byte("source"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Add(jobSpec(in, out)); err != nil {
			t.Fatal(err)
		}
	}
	waitForAll(t, manager, count, model.JobCompleted)
	manager.Shutdown()

	orderRank := map[model.JobState]int{
		model.JobQueued:    1,
		model.JobProbing:   2,
		model.JobRunning:   3,
		model.JobCompleted: 4,
	}
	mu.Lock()
	defer mu.Unlock()
	for id, states := range history {
		if len(states) != 4 {
			t.Errorf("job %s observed states %v, want 4 transitions", id, states)
			continue
		}
		for i := 1; i < len(states); i++ {
			if orderRank[states[i]] <= orderRank[states[i-1]] {
				t.Errorf("job %s out-of-order events: %v", id, states)
			}
		}
	}
}

func TestValidateTargetRejectsDirAndInputAliasAndCropOverflowAndSameLayout(t *testing.T) {
	dir := t.TempDir()
	inFile := filepath.Join(dir, "movie.mp4")
	if err := os.WriteFile(inFile, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "out-dir")
	if err := os.Mkdir(subDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := validateTarget(subDir, []string{inFile}); err == nil {
		t.Fatal("existing directory accepted as output target")
	}
	if err := validateTarget(inFile, []string{inFile}); err == nil {
		t.Fatal("input file accepted as output target")
	}

	// Crop overflow check against video dimensions.
	info := media.MediaInfo{
		DurationSeconds: 5,
		Streams:         []media.StreamInfo{{Index: 0, Type: "video", Codec: "h264", Width: 1920, Height: 1080}},
	}
	overflowSpec := jobSpec(inFile, filepath.Join(dir, "out.mp4"))
	overflowSpec.Crop = &model.CropRect{X: 1900, Y: 0, Width: 40, Height: 100}
	if err := validateSpecForInput(overflowSpec, info); err == nil {
		t.Fatal("out-of-bounds crop accepted")
	}

	// sameLayout ignores unselected cover art/data tracks and allows different source codecs.
	spec := jobSpec(inFile, filepath.Join(dir, "joined.mp4"))
	spec.Profile.AudioEncoder = "aac"
	a := media.MediaInfo{Streams: []media.StreamInfo{
		{Index: 0, Type: "video", Codec: "h264", Width: 1280, Height: 720},
		{Index: 1, Type: "audio", Codec: "aac", Channels: 2},
		{Index: 2, Type: "data", Codec: "tmcd"},
		{Index: 3, Type: "attached_pic", Codec: "png"},
	}}
	b := media.MediaInfo{Streams: []media.StreamInfo{
		{Index: 0, Type: "video", Codec: "hevc", Width: 1280, Height: 720},
		{Index: 1, Type: "audio", Codec: "mp3", Channels: 2},
	}}
	if !sameLayout(spec, a, b) {
		t.Fatal("sameLayout falsely rejected clips differing only in codec and unselected data/cover tracks")
	}
	bDiffSize := media.MediaInfo{Streams: []media.StreamInfo{
		{Index: 0, Type: "video", Codec: "hevc", Width: 640, Height: 360},
		{Index: 1, Type: "audio", Codec: "mp3", Channels: 2},
	}}
	if sameLayout(spec, a, bDiffSize) {
		t.Fatal("sameLayout accepted different unscaled resolutions")
	}
	spec.Width, spec.Height = 640, 360
	if !sameLayout(spec, a, bDiffSize) {
		t.Fatal("sameLayout rejected different resolutions even though scale filter normalizes them")
	}
}

func TestProgressThrottlingEmitsFirstAndFinalProgress(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input, output := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4")
	if err := os.WriteFile(input, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	// Emit 40 rapid progress blocks in a tight loop.
	burst := executable(t, "#!/bin/sh\nfor arg do output=$arg; done\nprintf encoded > \"$output\"\ni=1\nwhile [ $i -le 40 ]; do\n  printf 'frame=%d\\nout_time_ms=%d\\nspeed=10x\\nprogress=continue\\n' \"$i\" \"$((i*10000))\"\n  i=$((i+1))\ndone\nprintf 'frame=41\\nout_time_ms=1000000\\nspeed=10x\\nprogress=end\\n'\n")
	var progressCount atomic.Int32
	var lastFrame atomic.Int64
	manager, err := NewManager(ffmpeg.NewEngine(burst, probeHelper(t)), 1, nil, func(_ string, p model.Progress) {
		progressCount.Add(1)
		lastFrame.Store(p.Frame)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	j, err := manager.Add(jobSpec(input, output))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, j.ID, model.JobCompleted)
	if got := progressCount.Load(); got < 2 || got >= 40 {
		t.Fatalf("throttled progress count = %d, want between 2 and 39", got)
	}
	if lastFrame.Load() != 41 {
		t.Fatalf("final progress frame = %d, want 41", lastFrame.Load())
	}
}

func TestManagerRealFFmpegSubtitleBurnInAndAudioOnly(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("real ffmpeg not installed")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("real ffprobe not installed")
	}
	dir := t.TempDir()
	subPath := filepath.Join(dir, "sub.srt")
	if err := os.WriteFile(subPath, []byte("1\n00:00:00,000 --> 00:00:02,000\nBurn-in OK\n"), 0600); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "Director's Cut.mkv")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, ffmpegPath,
		"-y", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-i", subPath,
		"-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-c:s", "srt",
		input,
	).CombinedOutput(); err != nil {
		t.Fatalf("create test mkv: %v: %s", err, out)
	}

	engine := ffmpeg.NewEngine(ffmpegPath, ffprobePath)
	manager, err := NewManager(engine, 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}

	// Job 1: Burn-in subtitle at global stream index 2 (subtitle ordinal 0) with apostrophe filename.
	subIdx := 2
	burnOut := filepath.Join(dir, "burned.mp4")
	jBurn, err := manager.Add(model.JobSpec{
		Mode:           model.JobModeIndividual,
		Inputs:         []string{input},
		OutputPath:     burnOut,
		Profile:        config.Profile{ID: "mp4", Name: "MP4", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac", VideoOptions: map[string]string{"preset": "ultrafast"}},
		SubtitleStream: &subIdx,
		SubtitleMode:   model.SubtitleModeBurn,
	})
	if err != nil {
		t.Fatalf("Add subtitle burn job failed: %v", err)
	}

	// Job 2: Audio-only ADTS extraction from video file.
	aacOut := filepath.Join(dir, "extracted.aac")
	jAudio, err := manager.Add(model.JobSpec{
		Mode:       model.JobModeIndividual,
		Inputs:     []string{input},
		OutputPath: aacOut,
		Profile:    config.Profile{ID: "audio-aac", Name: "AAC", Container: "adts", AudioEncoder: "aac", AudioOptions: map[string]string{"b:a": "128k"}},
	})
	if err != nil {
		t.Fatalf("Add audio-only job failed: %v", err)
	}

	waitForState(t, manager, jBurn.ID, model.JobCompleted)
	waitForState(t, manager, jAudio.ID, model.JobCompleted)

	if st, err := os.Stat(burnOut); err != nil || st.Size() == 0 {
		t.Fatalf("burned output missing or empty: %v", err)
	}
	if st, err := os.Stat(aacOut); err != nil || st.Size() == 0 {
		t.Fatalf("audio output missing or empty: %v", err)
	}
}

func TestPauseQueueLetsRunningFinishHoldsQueuedAndResumes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	gate := filepath.Join(dir, "release-first")
	firstFlag := filepath.Join(dir, "first-ran")
	gatedFFmpeg := executable(t, fmt.Sprintf(`#!/bin/sh
for arg do output=$arg; done
if [ ! -f %q ]; then
  touch %q
  printf 'frame=1\nout_time_us=100000\nspeed=1.0x\nprogress=continue\n'
  while [ ! -f %q ]; do
    sleep 0.01
  done
fi
printf 'encoded-data' > "$output"
printf 'frame=30\nout_time_us=1000000\nspeed=2.0x\nprogress=end\n'
`, firstFlag, firstFlag, gate))

	manager, err := NewManager(ffmpeg.NewEngine(gatedFFmpeg, probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()

	if started, paused := manager.QueueStatus(); started || paused {
		t.Fatalf("initial QueueStatus() = (%v, %v), want (false, false)", started, paused)
	}

	makeInput := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("source-bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	j1, err := manager.Add(jobSpec(makeInput("in1.mp4"), filepath.Join(dir, "out1.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	j2, err := manager.Add(jobSpec(makeInput("in2.mp4"), filepath.Join(dir, "out2.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	j3, err := manager.Add(jobSpec(makeInput("in3.mp4"), filepath.Join(dir, "out3.mp4")))
	if err != nil {
		t.Fatal(err)
	}

	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	if started, paused := manager.QueueStatus(); !started || paused {
		t.Fatalf("QueueStatus() after StartQueue = (%v, %v), want (true, false)", started, paused)
	}
	waitForState(t, manager, j1.ID, model.JobRunning)

	// Pause while j1 is actively encoding.
	if err := manager.PauseQueue(); err != nil {
		t.Fatalf("PauseQueue failed: %v", err)
	}
	if started, paused := manager.QueueStatus(); !started || !paused {
		t.Fatalf("QueueStatus() after PauseQueue = (%v, %v), want (true, true)", started, paused)
	}

	// Adding another job while paused must keep it queued without starting.
	j4, err := manager.Add(jobSpec(makeInput("in4.mp4"), filepath.Join(dir, "out4.mp4")))
	if err != nil {
		t.Fatal(err)
	}

	// Release j1: it MUST complete gracefully without being killed, while j2/j3/j4 stay queued.
	if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, j1.ID, model.JobCompleted)

	time.Sleep(150 * time.Millisecond)
	if manager.HasActive() {
		t.Fatal("HasActive() = true while queue is paused and j1 finished")
	}
	byID := make(map[string]model.Job)
	for _, j := range manager.GetJobs() {
		byID[j.ID] = j
	}
	for _, id := range []string{j2.ID, j3.ID, j4.ID} {
		if got := byID[id].State; got != model.JobQueued {
			t.Fatalf("job %s state while paused = %q, want %q", id, got, model.JobQueued)
		}
	}

	// Resume via StartQueue: remaining queued jobs must complete.
	if err := manager.StartQueue(); err != nil {
		t.Fatalf("resume StartQueue failed: %v", err)
	}
	if started, paused := manager.QueueStatus(); !started || paused {
		t.Fatalf("QueueStatus() after resume = (%v, %v), want (true, false)", started, paused)
	}
	waitForAll(t, manager, 4, model.JobCompleted)

	manager.Shutdown()
	if err := manager.PauseQueue(); err == nil {
		t.Fatal("expected PauseQueue error after Shutdown")
	}
}

func TestRetryFailedJobsSkipsNonFailedAndConflictedJobs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "in.mp4")
	if err := os.WriteFile(input, []byte("source-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	failMarker := filepath.Join(dir, "should-fail")
	if err := os.WriteFile(failMarker, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	toggleFFmpeg := executable(t, fmt.Sprintf(`#!/bin/sh
if [ -f %q ]; then
  echo "simulated fail" >&2
  exit 1
fi
for arg do output=$arg; done
printf 'ok-output' > "$output"
printf 'frame=1\nout_time_us=1000000\nspeed=1.0x\nprogress=end\n'
`, failMarker))

	manager, err := NewManager(ffmpeg.NewEngine(toggleFFmpeg, probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()

	// Empty queue: 0, nil.
	if n, err := manager.RetryFailedJobs(); err != nil || n != 0 {
		t.Fatalf("RetryFailedJobs on empty queue = (%d, %v), want (0, nil)", n, err)
	}

	// Add 3 jobs that will fail, plus 1 that we cancel before start.
	outConflict := filepath.Join(dir, "conflict.mp4")
	jConflict, err := manager.Add(jobSpec(input, outConflict))
	if err != nil {
		t.Fatal(err)
	}
	jCancel, err := manager.Add(jobSpec(input, filepath.Join(dir, "cancelled.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Cancel(jCancel.ID); err != nil {
		t.Fatal(err)
	}

	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, jConflict.ID, model.JobFailed)

	// Pause queue and reserve outConflict with a new queued job so jConflict cannot be retried.
	if err := manager.PauseQueue(); err != nil {
		t.Fatal(err)
	}
	jHolder, err := manager.Add(jobSpec(input, outConflict))
	if err != nil {
		t.Fatalf("failed to reserve outConflict after jConflict failed: %v", err)
	}

	// Only failed job is jConflict and its output is reserved -> must return (0, err)!
	if n, err := manager.RetryFailedJobs(); err == nil || n != 0 {
		t.Fatalf("RetryFailedJobs with only conflicted failed job = (%d, %v), want (0, error)", n, err)
	}

	// Add two more jobs that fail (one targeting a fresh path, two sharing dupOut).
	outFree := filepath.Join(dir, "free.mp4")
	outDup := filepath.Join(dir, "dup.mp4")
	jFree, err := manager.Add(jobSpec(input, outFree))
	if err != nil {
		t.Fatal(err)
	}
	jDup1, err := manager.Add(jobSpec(input, outDup))
	if err != nil {
		t.Fatal(err)
	}
	// Release jHolder temporarily so jFree and jDup1 can run and fail cleanly.
	if err := manager.RemoveJob(jHolder.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, jFree.ID, model.JobFailed)
	waitForState(t, manager, jDup1.ID, model.JobFailed)

	// Add a second failed job targeting outDup as well!
	jDup2, err := manager.Add(jobSpec(input, outDup))
	if err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, jDup2.ID, model.JobFailed)

	// Add a completed job as well (should never be retried).
	if err := os.Remove(failMarker); err != nil {
		t.Fatal(err)
	}
	jDone, err := manager.Add(jobSpec(input, filepath.Join(dir, "done.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, jDone.ID, model.JobCompleted)

	// Pause queue and reserve outConflict with a new queued job.
	if err := manager.PauseQueue(); err != nil {
		t.Fatal(err)
	}
	jHolder, err = manager.Add(jobSpec(input, outConflict))
	if err != nil {
		t.Fatal(err)
	}

	// Now failed jobs are: jConflict (reserved by jHolder), jFree (free), jDup1 (free), jDup2 (same path as jDup1).
	// Non-failed jobs: jCancel (cancelled), jDone (completed), jHolder (queued).
	// RetryFailedJobs while paused must re-queue jFree + jDup1 (count=2), skip jConflict & jDup2, leave jCancel & jDone untouched,
	// and NOT execute any queued jobs while paused!
	retried, err := manager.RetryFailedJobs()
	if err != nil {
		t.Fatalf("RetryFailedJobs returned unexpected error: %v", err)
	}
	if retried != 2 {
		t.Fatalf("RetryFailedJobs() = %d, want 2 (jFree + jDup1)", retried)
	}

	time.Sleep(100 * time.Millisecond)
	byID := make(map[string]model.Job)
	for _, j := range manager.GetJobs() {
		byID[j.ID] = j
	}
	if byID[jFree.ID].State != model.JobQueued || byID[jFree.ID].ElapsedMs != 0 || byID[jFree.ID].OutputSizeBytes != 0 {
		t.Fatalf("jFree not cleanly queued: %+v", byID[jFree.ID])
	}
	if byID[jDup1.ID].State != model.JobQueued {
		t.Fatalf("jDup1 state = %q, want queued", byID[jDup1.ID].State)
	}
	if byID[jDup2.ID].State != model.JobFailed {
		t.Fatalf("jDup2 state = %q, want failed (skipped due to jDup1 reservation)", byID[jDup2.ID].State)
	}
	if byID[jConflict.ID].State != model.JobFailed {
		t.Fatalf("jConflict state = %q, want failed (skipped due to jHolder reservation)", byID[jConflict.ID].State)
	}
	if byID[jCancel.ID].State != model.JobCancelled {
		t.Fatalf("jCancel state = %q, want cancelled", byID[jCancel.ID].State)
	}
	if byID[jDone.ID].State != model.JobCompleted {
		t.Fatalf("jDone state = %q, want completed", byID[jDone.ID].State)
	}

	// Resume queue: jHolder, jFree, jDup1 all complete!
	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, jHolder.ID, model.JobCompleted)
	waitForState(t, manager, jFree.ID, model.JobCompleted)
	waitForState(t, manager, jDup1.ID, model.JobCompleted)

	manager.Shutdown()
	if _, err := manager.RetryFailedJobs(); err == nil {
		t.Fatal("expected RetryFailedJobs error after Shutdown")
	}
}

func TestJobMetricsPopulatedAndResetOnRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX scripts")
	}
	dir := t.TempDir()
	in1 := filepath.Join(dir, "in1.mp4")
	in2 := filepath.Join(dir, "in2.mp4")
	in1Bytes := []byte("0123456789abcdef") // 16 bytes
	in2Bytes := []byte("hello world!")     // 12 bytes
	if err := os.WriteFile(in1, in1Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in2, in2Bytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Script fails on first encode of failOnce, succeeds on subsequent runs writing 21 bytes.
	failFlag := filepath.Join(dir, "fail-once")
	if err := os.WriteFile(failFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	outContent := "encoded-output-21byte"
	script := executable(t, fmt.Sprintf(`#!/bin/sh
if [ -f %q ]; then
  rm -f %q
  echo "transient boom" >&2
  exit 1
fi
for arg do output=$arg; done
printf %q > "$output"
printf 'frame=1\nout_time_us=1000000\nspeed=1.0x\nprogress=end\n'
`, failFlag, failFlag, outContent))

	var eventMu sync.Mutex
	events := make(map[string][]model.Job)
	manager, err := NewManager(ffmpeg.NewEngine(script, probeHelper(t)), 1, func(job model.Job) {
		eventMu.Lock()
		events[job.ID] = append(events[job.ID], job)
		eventMu.Unlock()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Shutdown()

	// 1. Single-input job: verify InputSizeBytes immediately on Add, ElapsedMs on fail, reset on retry, OutputSizeBytes & ElapsedMs on complete.
	j1, err := manager.Add(jobSpec(in1, filepath.Join(dir, "out1.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	if j1.InputSizeBytes != int64(len(in1Bytes)) {
		t.Fatalf("Add InputSizeBytes = %d, want %d", j1.InputSizeBytes, len(in1Bytes))
	}
	if j1.OutputSizeBytes != 0 || j1.ElapsedMs != 0 {
		t.Fatalf("queued job metrics = (out=%d, elapsed=%d), want (0, 0)", j1.OutputSizeBytes, j1.ElapsedMs)
	}

	// 2. Concatenate multi-input job: InputSizeBytes must equal sum of all inputs.
	concatSpec := model.JobSpec{
		Mode:       model.JobModeConcatenate,
		Inputs:     []string{in1, in2},
		OutputPath: filepath.Join(dir, "concat.mp4"),
		Profile:    config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264"},
	}
	jConcat, err := manager.Add(concatSpec)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(len(in1Bytes) + len(in2Bytes)); jConcat.InputSizeBytes != want {
		t.Fatalf("concat InputSizeBytes = %d, want %d", jConcat.InputSizeBytes, want)
	}

	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, j1.ID, model.JobFailed)
	waitForState(t, manager, jConcat.ID, model.JobCompleted)

	findJob := func(id string) model.Job {
		for _, j := range manager.GetJobs() {
			if j.ID == id {
				return j
			}
		}
		t.Fatalf("job %s not found", id)
		return model.Job{}
	}

	failed := findJob(j1.ID)
	if failed.InputSizeBytes != int64(len(in1Bytes)) {
		t.Fatalf("failed InputSizeBytes = %d, want %d", failed.InputSizeBytes, len(in1Bytes))
	}
	if failed.OutputSizeBytes != 0 {
		t.Fatalf("failed OutputSizeBytes = %d, want 0", failed.OutputSizeBytes)
	}
	if failed.ElapsedMs < 1 {
		t.Fatalf("failed ElapsedMs = %d, want >= 1", failed.ElapsedMs)
	}

	// Retry j1: OutputSizeBytes & ElapsedMs must reset to 0 while InputSizeBytes is preserved.
	if err := manager.PauseQueue(); err != nil {
		t.Fatal(err)
	}
	retried, err := manager.RetryJob(j1.ID)
	if err != nil {
		t.Fatalf("RetryJob failed: %v", err)
	}
	if retried.InputSizeBytes != int64(len(in1Bytes)) || retried.OutputSizeBytes != 0 || retried.ElapsedMs != 0 {
		t.Fatalf("retried job metrics = (in=%d, out=%d, elapsed=%d), want (%d, 0, 0)",
			retried.InputSizeBytes, retried.OutputSizeBytes, retried.ElapsedMs, len(in1Bytes))
	}

	if err := manager.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, manager, j1.ID, model.JobCompleted)

	done := findJob(j1.ID)
	if done.InputSizeBytes != int64(len(in1Bytes)) {
		t.Fatalf("completed InputSizeBytes = %d, want %d", done.InputSizeBytes, len(in1Bytes))
	}
	if done.OutputSizeBytes != int64(len(outContent)) {
		t.Fatalf("completed OutputSizeBytes = %d, want %d", done.OutputSizeBytes, len(outContent))
	}
	if done.ElapsedMs < 1 {
		t.Fatalf("completed ElapsedMs = %d, want >= 1", done.ElapsedMs)
	}

	// Verify the final completed event emitted to onJob carried the same metrics.
	eventMu.Lock()
	j1Events := append([]model.Job(nil), events[j1.ID]...)
	eventMu.Unlock()
	if len(j1Events) == 0 {
		t.Fatal("expected job events for j1")
	}
	lastEvt := j1Events[len(j1Events)-1]
	if lastEvt.State != model.JobCompleted || lastEvt.OutputSizeBytes != int64(len(outContent)) || lastEvt.ElapsedMs < 1 || lastEvt.InputSizeBytes != int64(len(in1Bytes)) {
		t.Fatalf("final completed event missing metrics: %+v", lastEvt)
	}

	// 3. Cancelled while running records ElapsedMs >= 1; cancelled while queued keeps ElapsedMs == 0.
	cancelMgr, err := NewManager(ffmpeg.NewEngine(partialSleepHelper(t), probeHelper(t)), 1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelMgr.Shutdown()
	jRunCancel, err := cancelMgr.Add(jobSpec(in1, filepath.Join(dir, "run-cancel.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	jQueueCancel, err := cancelMgr.Add(jobSpec(in1, filepath.Join(dir, "queue-cancel.mp4")))
	if err != nil {
		t.Fatal(err)
	}
	if err := cancelMgr.Cancel(jQueueCancel.ID); err != nil {
		t.Fatal(err)
	}
	if err := cancelMgr.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, cancelMgr, jRunCancel.ID, model.JobRunning)
	if err := cancelMgr.Cancel(jRunCancel.ID); err != nil {
		t.Fatal(err)
	}
	waitForState(t, cancelMgr, jRunCancel.ID, model.JobCancelled)

	for _, j := range cancelMgr.GetJobs() {
		if j.ID == jQueueCancel.ID && (j.ElapsedMs != 0 || j.OutputSizeBytes != 0) {
			t.Fatalf("queued-cancelled job metrics = (out=%d, elapsed=%d), want (0, 0)", j.OutputSizeBytes, j.ElapsedMs)
		}
		if j.ID == jRunCancel.ID && (j.ElapsedMs < 1 || j.OutputSizeBytes != 0) {
			t.Fatalf("running-cancelled job metrics = (out=%d, elapsed=%d), want (0, >=1)", j.OutputSizeBytes, j.ElapsedMs)
		}
	}
}
