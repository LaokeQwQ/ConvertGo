package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"ConvertGo/internal/config"
	"ConvertGo/internal/ffmpeg"
	"ConvertGo/internal/jobs"
	"ConvertGo/internal/media"
	"ConvertGo/internal/model"
	"ConvertGo/internal/platform"
	"ConvertGo/internal/update"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	sleepStatusEvent    = "sleep:status"
	queueStatusEvent    = "queue:status"
	ffprobeCheckTimeout = 10 * time.Second
	maxFFprobeOutBytes  = 4 * 1024
)

var (
	executablePath = os.Executable
	semverPattern  = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

	builtInProfileIDs = map[string]bool{
		"mp4-h264-aac":  true,
		"mp4-hevc-aac":  true,
		"webm-vp9-opus": true,
		"audio-mp3":     true,
		"audio-aac":     true,
		"audio-flac":    true,
	}
)

type jobProgressEvent struct {
	JobID    string         `json:"jobID"`
	Progress model.Progress `json:"progress"`
}

// App is the local media and desktop boundary exposed to the Wails frontend.
//
// Lock ordering (never invert):
//   - settingsOpMu -> settingsMu
//   - profileMu is independent of settingsOpMu/settingsMu/sleepMu
//   - sleepMu and settingsMu are never held simultaneously
type App struct {
	settingsOpMu sync.Mutex
	profileMu    sync.Mutex

	settingsMu         sync.Mutex
	ctx                context.Context
	cancel             context.CancelFunc
	shuttingDown       bool
	fileDropRegistered bool
	settings           config.Settings
	settingsErr        error
	engine             *ffmpeg.Engine
	manager            *jobs.Manager

	sleepMu        sync.Mutex
	sleepJobs      map[string]bool
	sleepRelease   func()
	sleepError     string
	sleepCancel    context.CancelFunc
	sleepGen       uint64
	sleepAcquiring bool

	// Optional hooks for deterministic unit testing without a live GUI runtime.
	emitEvent          func(event string, data ...any)
	inhibitSleep       func(ctx context.Context) (func(), error)
	messageDialog      func(ctx context.Context, opts wailsruntime.MessageDialogOptions) (string, error)
	openMultipleDialog func(ctx context.Context, opts wailsruntime.OpenDialogOptions) ([]string, error)
	openFileDialog     func(ctx context.Context, opts wailsruntime.OpenDialogOptions) (string, error)
	openDirDialog      func(ctx context.Context, opts wailsruntime.OpenDialogOptions) (string, error)
	saveFileDialog     func(ctx context.Context, opts wailsruntime.SaveDialogOptions) (string, error)
	registerFileDrop   func(ctx context.Context, cb func(x, y int, paths []string))
	unregisterFileDrop func(ctx context.Context)
	openFile           func(path string) error
	revealInFolder     func(path string) error
	updateCheck        func(ctx context.Context, repository string, source update.UpdateSource) (update.Release, error)
	updateDownload     func(ctx context.Context, release update.Release, target update.RuntimeTarget, dst string) error
}

func NewApp() *App {
	return &App{sleepJobs: make(map[string]bool)}
}

func (a *App) startup(ctx context.Context) {
	appCtx, cancel := context.WithCancel(ctx)
	settings, err := config.LoadSettings()

	a.settingsMu.Lock()
	a.ctx = appCtx
	a.cancel = cancel
	a.shuttingDown = false
	a.settings = settings
	a.settingsErr = err
	if err == nil {
		a.configureEngineLocked(settings)
	}
	a.fileDropRegistered = true
	a.settingsMu.Unlock()

	a.callOnFileDrop(ctx, func(_ int, _ int, paths []string) {
		if len(paths) > 0 {
			a.emit("files:dropped", paths)
		}
	})
}

func (a *App) beforeClose(ctx context.Context) bool {
	if !a.hasActiveJobs() {
		return false
	}
	dialogCtx := ctx
	if dialogCtx == nil {
		dialogCtx = a.context()
	}
	if dialogCtx == nil {
		return false
	}
	a.settingsMu.Lock()
	locale := a.settings.Locale
	a.settingsMu.Unlock()

	opts, confirmValue := closeConfirmDialogOptions(locale, runtime.GOOS)
	choice, err := a.callMessageDialog(dialogCtx, opts)
	if err != nil {
		return false
	}
	trimmed := strings.TrimSpace(choice)
	if trimmed == confirmValue || strings.EqualFold(trimmed, "yes") {
		return false
	}
	return true
}

func closeConfirmDialogOptions(locale, goos string) (wailsruntime.MessageDialogOptions, string) {
	isEnglish := locale == "en-US"
	if isEnglish {
		opts := wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.QuestionDialog,
			Title:   "Active conversions",
			Message: "Media conversions are still in progress. Stop active conversions and quit ConvertGo?",
		}
		if goos == "darwin" {
			opts.Buttons = []string{"Stop and Quit", "Cancel"}
			opts.DefaultButton = "Cancel"
			opts.CancelButton = "Cancel"
			return opts, "Stop and Quit"
		}
		opts.Buttons = []string{"Yes", "No"}
		opts.DefaultButton = "No"
		opts.CancelButton = "No"
		return opts, "Yes"
	}

	opts := wailsruntime.MessageDialogOptions{
		Type:    wailsruntime.QuestionDialog,
		Title:   "正在进行转换",
		Message: "仍有任务正在转换。确定要停止当前转换并退出 ConvertGo 吗？",
	}
	if goos == "darwin" {
		opts.Buttons = []string{"停止并退出", "取消"}
		opts.DefaultButton = "取消"
		opts.CancelButton = "取消"
		return opts, "停止并退出"
	}
	opts.Buttons = []string{"Yes", "No"}
	opts.DefaultButton = "No"
	opts.CancelButton = "No"
	return opts, "Yes"
}

func (a *App) shutdown(context.Context) {
	a.settingsMu.Lock()
	a.shuttingDown = true
	manager := a.manager
	cancel := a.cancel
	ctx := a.ctx
	unregisterDrop := a.fileDropRegistered
	a.fileDropRegistered = false
	a.settingsMu.Unlock()

	if manager != nil {
		manager.Shutdown()
	}
	a.releaseSleepInhibitor()
	if cancel != nil {
		cancel()
	}
	if unregisterDrop && ctx != nil {
		a.callOnFileDropOff(ctx)
	}
}

func (a *App) configureEngineLocked(settings config.Settings) {
	ffmpegPath, ffprobePath, err := resolveFFmpegPaths(settings.FFmpegPath)
	if err != nil {
		a.settingsErr = err
		return
	}
	engine := ffmpeg.NewEngine(ffmpegPath, ffprobePath)
	manager, err := jobs.NewManager(engine, settings.MaxConcurrentJobs, a.onJobChanged, a.onJobProgress)
	if err != nil {
		a.settingsErr = err
		return
	}
	a.engine = engine
	a.manager = manager
}

func resolveFFmpegPaths(override string) (string, string, error) {
	if override != "" {
		return override, filepath.Join(filepath.Dir(override), executableName("ffprobe")), nil
	}
	return bundledFFmpegPaths()
}

func bundledFFmpegPaths() (string, string, error) {
	executable, err := executablePath()
	if err != nil {
		return "", "", fmt.Errorf("locate ConvertGo executable for bundled FFmpeg: %w", err)
	}
	if resolved, evalErr := filepath.EvalSymlinks(executable); evalErr == nil && resolved != "" {
		executable = resolved
	}
	root := filepath.Join(filepath.Dir(executable), "resources", "ffmpeg", runtime.GOOS+"-"+runtime.GOARCH)
	return filepath.Join(root, executableName("ffmpeg")), filepath.Join(root, executableName("ffprobe")), nil
}

func executableName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func (a *App) context() context.Context {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	return a.ctx
}

func (a *App) baseContext() context.Context {
	if ctx := a.context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func (a *App) runtimeComponents() (*ffmpeg.Engine, *jobs.Manager, error) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	if a.settingsErr != nil {
		return nil, nil, a.settingsErr
	}
	if a.engine == nil || a.manager == nil {
		return nil, nil, errors.New("ConvertGo media engine is not initialized")
	}
	return a.engine, a.manager, nil
}

func (a *App) validRuntime() error {
	_, _, err := a.runtimeComponents()
	return err
}

func (a *App) ProbeFile(path string) (media.MediaInfo, error) {
	engine, _, err := a.runtimeComponents()
	if err != nil {
		return media.MediaInfo{}, err
	}
	return media.Probe(a.baseContext(), engine.FFprobePath(), path)
}

func selectFilesOptions(goos string) wailsruntime.OpenDialogOptions {
	opts := wailsruntime.OpenDialogOptions{
		Title: "Add media files",
	}
	if goos == "darwin" {
		// Under Wails v2.17.1 USE_NEW_FILTERS, passing Pattern: "*" crashes or
		// disables all files in NSOpenPanel. Omitting Filters enables all files safely.
		return opts
	}
	allPattern := "*"
	if goos == "windows" {
		allPattern = "*.*"
	}
	opts.Filters = []wailsruntime.FileFilter{
		{
			DisplayName: "Media files",
			Pattern:     "*.mp4;*.mkv;*.mov;*.webm;*.avi;*.flv;*.m4v;*.ts;*.m2ts;*.mts;*.mpg;*.mpeg;*.wmv;*.3gp;*.ogv;*.mp3;*.aac;*.m4a;*.flac;*.wav;*.ogg;*.opus;*.wma;*.aiff;*.aif",
		},
		{
			DisplayName: "All files",
			Pattern:     allPattern,
		},
	}
	return opts
}

func (a *App) SelectFiles() ([]string, error) {
	ctx := a.context()
	if ctx == nil {
		return nil, errors.New("file picker is unavailable before application startup")
	}
	paths, err := a.callOpenMultipleDialog(ctx, selectFilesOptions(runtime.GOOS))
	if err != nil {
		return nil, err
	}
	if paths == nil {
		return []string{}, nil
	}
	return paths, nil
}

func (a *App) SelectFFmpegPath() (string, error) {
	ctx := a.context()
	if ctx == nil {
		return "", errors.New("file picker is unavailable before application startup")
	}
	return a.callOpenFileDialog(ctx, wailsruntime.OpenDialogOptions{Title: "Select local FFmpeg executable"})
}

func (a *App) SelectOutputDirectory() (string, error) {
	ctx := a.context()
	if ctx == nil {
		return "", errors.New("directory picker is unavailable before application startup")
	}
	return a.callOpenDirDialog(ctx, wailsruntime.OpenDialogOptions{
		Title:                "Select output folder",
		CanCreateDirectories: true,
	})
}

func (a *App) SelectOutputFile(defaultDir, defaultFilename string) (string, error) {
	ctx := a.context()
	if ctx == nil {
		return "", errors.New("file picker is unavailable before application startup")
	}
	dir := strings.TrimSpace(defaultDir)
	if dir != "" {
		if strings.ContainsRune(dir, 0) {
			dir = ""
		} else if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			dir = ""
		}
	}
	filename := strings.TrimSpace(defaultFilename)
	if filename != "" {
		if strings.ContainsRune(filename, 0) {
			filename = ""
		} else {
			base := filepath.Base(filename)
			if base == "." || base == ".." || base == string(filepath.Separator) {
				filename = ""
			} else {
				filename = base
			}
		}
	}
	return a.callSaveFileDialog(ctx, wailsruntime.SaveDialogOptions{
		Title:                "Select output file",
		DefaultDirectory:     dir,
		DefaultFilename:      filename,
		CanCreateDirectories: true,
	})
}

func (a *App) RevealInFolder(path string) error {
	if err := media.ValidateLocalPath(path); err != nil {
		return err
	}
	return a.callRevealInFolder(path)
}

func (a *App) GetMaxConcurrency() int {
	return max(1, runtime.NumCPU())
}

func (a *App) hasActiveJobs() bool {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	return manager != nil && manager.HasActive()
}

func (a *App) AddJob(spec model.JobSpec) (model.Job, error) {
	_, manager, err := a.runtimeComponents()
	if err != nil {
		return model.Job{}, err
	}
	return manager.Add(spec)
}

func (a *App) GetJobs() []model.Job {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return []model.Job{}
	}
	return manager.GetJobs()
}

type QueueStatus struct {
	Started bool `json:"started"`
	Paused  bool `json:"paused"`
}

func (a *App) GetQueueStatus() QueueStatus {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return QueueStatus{}
	}
	started, paused := manager.QueueStatus()
	return QueueStatus{Started: started, Paused: paused}
}

func (a *App) StartQueue() error {
	_, manager, err := a.runtimeComponents()
	if err != nil {
		return err
	}
	if err := manager.StartQueue(); err != nil {
		return err
	}
	started, paused := manager.QueueStatus()
	a.emit(queueStatusEvent, QueueStatus{Started: started, Paused: paused})
	return nil
}

func (a *App) PauseQueue() error {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return errors.New("ConvertGo media engine is not initialized")
	}
	if err := manager.PauseQueue(); err != nil {
		return err
	}
	started, paused := manager.QueueStatus()
	a.emit(queueStatusEvent, QueueStatus{Started: started, Paused: paused})
	return nil
}

func (a *App) RetryJob(jobID string) (model.Job, error) {
	_, manager, err := a.runtimeComponents()
	if err != nil {
		return model.Job{}, err
	}
	return manager.RetryJob(jobID)
}

func (a *App) RetryFailedJobs() (int, error) {
	_, manager, err := a.runtimeComponents()
	if err != nil {
		return 0, err
	}
	return manager.RetryFailedJobs()
}

func (a *App) CancelJob(jobID string) error {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return errors.New("ConvertGo media engine is not initialized")
	}
	return manager.Cancel(jobID)
}

func (a *App) CancelAllJobs() error {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return errors.New("ConvertGo media engine is not initialized")
	}
	return manager.CancelAll()
}

func (a *App) ClearFinishedJobs() (int, error) {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return 0, errors.New("ConvertGo media engine is not initialized")
	}
	return manager.ClearFinished(), nil
}

func (a *App) RemoveJob(jobID string) error {
	a.settingsMu.Lock()
	manager := a.manager
	a.settingsMu.Unlock()
	if manager == nil {
		return errors.New("ConvertGo media engine is not initialized")
	}
	return manager.RemoveJob(jobID)
}

func (a *App) GetSettings() (config.Settings, error) {
	a.settingsMu.Lock()
	if a.settingsErr == nil {
		settings := a.settings
		a.settingsMu.Unlock()
		return settings, nil
	}
	a.settingsMu.Unlock()

	a.settingsOpMu.Lock()
	defer a.settingsOpMu.Unlock()

	a.settingsMu.Lock()
	if a.settingsErr == nil {
		settings := a.settings
		a.settingsMu.Unlock()
		return settings, nil
	}
	if a.shuttingDown {
		a.settingsMu.Unlock()
		return config.Settings{}, errors.New("application is shutting down")
	}
	a.settingsMu.Unlock()

	settings, err := config.LoadSettings()
	if err != nil {
		a.settingsMu.Lock()
		a.settings = settings
		a.settingsErr = err
		a.settingsMu.Unlock()
		return config.Settings{}, err
	}
	if maxCPU := a.GetMaxConcurrency(); settings.MaxConcurrentJobs > maxCPU {
		err = fmt.Errorf("max_concurrent_jobs cannot exceed %d logical CPUs", maxCPU)
		a.settingsMu.Lock()
		a.settings = settings
		a.settingsErr = err
		a.settingsMu.Unlock()
		return config.Settings{}, err
	}

	ffmpegPath, ffprobePath, pathErr := resolveFFmpegPaths(settings.FFmpegPath)
	if pathErr != nil {
		a.settingsMu.Lock()
		a.settings = settings
		a.settingsErr = pathErr
		a.settingsMu.Unlock()
		return config.Settings{}, pathErr
	}
	newEngine := ffmpeg.NewEngine(ffmpegPath, ffprobePath)
	newManager, mgrErr := jobs.NewManager(newEngine, settings.MaxConcurrentJobs, a.onJobChanged, a.onJobProgress)
	if mgrErr != nil {
		a.settingsMu.Lock()
		a.settings = settings
		a.settingsErr = mgrErr
		a.settingsMu.Unlock()
		return config.Settings{}, mgrErr
	}

	a.settingsMu.Lock()
	if a.shuttingDown {
		a.settingsMu.Unlock()
		newManager.Shutdown()
		return config.Settings{}, errors.New("application is shutting down")
	}
	existingManager := a.manager
	if existingManager == nil {
		a.engine = newEngine
		a.manager = newManager
		a.settings = settings
		a.settingsErr = nil
		a.settingsMu.Unlock()
		a.updateSleepPreference(settings.PreventSleep)
		return settings, nil
	}
	a.settingsMu.Unlock()

	newManager.Shutdown()
	if err := existingManager.SetEngine(newEngine); err != nil {
		a.settingsMu.Lock()
		a.settingsErr = err
		a.settingsMu.Unlock()
		return config.Settings{}, err
	}
	if err := existingManager.SetMaxConcurrent(settings.MaxConcurrentJobs); err != nil {
		a.settingsMu.Lock()
		a.settingsErr = err
		a.settingsMu.Unlock()
		return config.Settings{}, err
	}
	a.settingsMu.Lock()
	a.engine = newEngine
	a.settings = settings
	a.settingsErr = nil
	a.settingsMu.Unlock()
	a.updateSleepPreference(settings.PreventSleep)
	return settings, nil
}

func (a *App) SaveSettings(settings config.Settings) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	if maxCPU := a.GetMaxConcurrency(); settings.MaxConcurrentJobs > maxCPU {
		return fmt.Errorf("max_concurrent_jobs cannot exceed %d logical CPUs", maxCPU)
	}

	a.settingsOpMu.Lock()
	defer a.settingsOpMu.Unlock()

	a.settingsMu.Lock()
	if a.shuttingDown {
		a.settingsMu.Unlock()
		return errors.New("application is shutting down")
	}
	manager, oldEngine := a.manager, a.engine
	old, oldErr := a.settings, a.settingsErr
	probeCtx := a.ctx
	a.settingsMu.Unlock()
	if probeCtx == nil {
		probeCtx = context.Background()
	}

	repairing := manager == nil || oldEngine == nil
	engineChanged := repairing || oldErr != nil || settings.FFmpegPath != old.FFmpegPath
	newEngine := oldEngine
	if engineChanged {
		ffmpegPath, ffprobePath, err := resolveFFmpegPaths(settings.FFmpegPath)
		if err != nil {
			return err
		}
		candidate := ffmpeg.NewEngine(ffmpegPath, ffprobePath)
		if _, err := candidate.Capabilities(probeCtx); err != nil {
			return fmt.Errorf("selected FFmpeg is not usable: %w", err)
		}
		if err := probeFFprobe(probeCtx, ffprobePath); err != nil {
			return fmt.Errorf("selected FFmpeg is not usable: %w", err)
		}
		newEngine = candidate
	}

	if repairing {
		newManager, err := jobs.NewManager(newEngine, settings.MaxConcurrentJobs, a.onJobChanged, a.onJobProgress)
		if err != nil {
			return err
		}
		if err := config.SaveSettings(settings); err != nil {
			newManager.Shutdown()
			return err
		}
		a.settingsMu.Lock()
		if a.shuttingDown {
			a.settingsMu.Unlock()
			newManager.Shutdown()
			return errors.New("application is shutting down")
		}
		a.settings = settings
		a.settingsErr = nil
		a.engine = newEngine
		a.manager = newManager
		a.settingsMu.Unlock()
		a.updateSleepPreference(settings.PreventSleep)
		return nil
	}

	concurrencyChanged := oldErr != nil || settings.MaxConcurrentJobs != old.MaxConcurrentJobs
	if err := config.SaveSettings(settings); err != nil {
		return err
	}
	if engineChanged {
		if err := manager.SetEngine(newEngine); err != nil {
			if oldErr == nil {
				if rollbackErr := config.SaveSettings(old); rollbackErr != nil {
					combined := fmt.Errorf("settings were saved but the FFmpeg engine could not change: %v; reverting settings also failed: %w", err, rollbackErr)
					a.settingsMu.Lock()
					a.settingsErr = combined
					a.settingsMu.Unlock()
					return combined
				}
			}
			return err
		}
	}
	if concurrencyChanged {
		if err := manager.SetMaxConcurrent(settings.MaxConcurrentJobs); err != nil {
			var restoreErr error
			if engineChanged && oldEngine != nil {
				restoreErr = manager.SetEngine(oldEngine)
			}
			var rollbackErr error
			if oldErr == nil {
				rollbackErr = config.SaveSettings(old)
			}
			if restoreErr != nil || rollbackErr != nil {
				combined := fmt.Errorf("queue settings were only partially applied: concurrency: %v; restore engine: %v; restore config: %v", err, restoreErr, rollbackErr)
				a.settingsMu.Lock()
				a.settingsErr = combined
				a.settingsMu.Unlock()
				return combined
			}
			return err
		}
	}
	a.settingsMu.Lock()
	a.settings, a.settingsErr, a.engine = settings, nil, newEngine
	a.settingsMu.Unlock()
	a.updateSleepPreference(settings.PreventSleep)
	return nil
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.max > 0 {
		remaining := b.max - b.buf.Len()
		if remaining > 0 {
			if len(p) > remaining {
				_, _ = b.buf.Write(p[:remaining])
			} else {
				_, _ = b.buf.Write(p)
			}
		}
	}
	return len(p), nil
}

func probeFFprobe(ctx context.Context, ffprobePath string) error {
	if strings.TrimSpace(ffprobePath) == "" {
		return errors.New("ffprobe executable path is required")
	}
	info, err := os.Stat(ffprobePath)
	if err != nil {
		return fmt.Errorf("sibling ffprobe %q is unavailable: %w", ffprobePath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("sibling ffprobe %q is a directory", ffprobePath)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, ffprobeCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobePath, "-version")
	platform.ConfigureCmd(cmd)
	out := &limitedBuffer{max: maxFFprobeOutBytes}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(out.buf.String()); msg != "" {
			return fmt.Errorf("sibling ffprobe %q failed -version check (%s): %w", ffprobePath, msg, err)
		}
		return fmt.Errorf("sibling ffprobe %q failed -version check: %w", ffprobePath, err)
	}
	return nil
}

func (a *App) ListProfiles() ([]config.Profile, error) {
	engine, _, err := a.runtimeComponents()
	if err != nil {
		return nil, err
	}
	capabilities, err := engine.Capabilities(a.baseContext())
	if err != nil {
		return nil, err
	}
	a.profileMu.Lock()
	saved, err := config.ListProfiles()
	a.profileMu.Unlock()
	if err != nil {
		return nil, err
	}
	profiles := builtInProfiles(capabilities)
	seen := make(map[string]bool, len(profiles)+len(saved))
	for _, profile := range profiles {
		seen[profile.ID] = true
	}
	for _, profile := range saved {
		if seen[profile.ID] || isBuiltInProfileID(profile.ID) {
			continue
		}
		if profileSupported(profile, capabilities) {
			profiles = append(profiles, profile)
		}
	}
	return profiles, nil
}

func (a *App) SaveProfile(profile config.Profile) error {
	if err := profile.Validate(); err != nil {
		return err
	}
	if isBuiltInProfileID(profile.ID) {
		return fmt.Errorf("built-in profile %q cannot be modified", profile.ID)
	}
	engine, _, err := a.runtimeComponents()
	if err != nil {
		return err
	}
	capabilities, err := engine.Capabilities(a.baseContext())
	if err != nil {
		return err
	}
	if !profileSupported(profile, capabilities) {
		return errors.New("profile refers to a container or encoder unavailable in this FFmpeg build")
	}

	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	profiles, err := config.ListProfiles()
	if err != nil {
		return err
	}
	updated := make([]config.Profile, 0, len(profiles)+1)
	replaced := false
	for _, current := range profiles {
		if current.ID == profile.ID {
			updated = append(updated, profile)
			replaced = true
		} else {
			updated = append(updated, current)
		}
	}
	if !replaced {
		updated = append(updated, profile)
	}
	return config.SaveProfiles(updated)
}

func (a *App) DeleteProfile(id string) error {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" || strings.ContainsRune(id, 0) {
		return errors.New("profile id must be nonempty")
	}
	if isBuiltInProfileID(id) {
		return fmt.Errorf("built-in profile %q cannot be deleted", id)
	}

	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	profiles, err := config.ListProfiles()
	if err != nil {
		return err
	}
	updated := make([]config.Profile, 0, len(profiles))
	found := false
	for _, current := range profiles {
		if current.ID == id {
			found = true
			continue
		}
		updated = append(updated, current)
	}
	if !found {
		return fmt.Errorf("profile %q not found", id)
	}
	return config.SaveProfiles(updated)
}

func isBuiltInProfileID(id string) bool {
	return builtInProfileIDs[id] || builtInProfileIDs[strings.TrimSpace(id)]
}

func builtInProfiles(capabilities ffmpeg.Capabilities) []config.Profile {
	candidates := []config.Profile{
		{
			ID:           "mp4-h264-aac",
			Name:         "MP4 H.264 / AAC",
			Container:    "mp4",
			VideoEncoder: "libx264",
			AudioEncoder: "aac",
			VideoOptions: map[string]string{
				"crf":      "23",
				"pix_fmt":  "yuv420p",
				"movflags": "+faststart",
			},
			AudioOptions: map[string]string{"b:a": "192k"},
		},
		{
			ID:           "mp4-hevc-aac",
			Name:         "MP4 HEVC / AAC",
			Container:    "mp4",
			VideoEncoder: "libx265",
			AudioEncoder: "aac",
			VideoOptions: map[string]string{
				"crf":      "28",
				"pix_fmt":  "yuv420p",
				"movflags": "+faststart",
				"tag:v":    "hvc1",
			},
			AudioOptions: map[string]string{"b:a": "192k"},
		},
		{
			ID:           "webm-vp9-opus",
			Name:         "WebM VP9 / Opus",
			Container:    "webm",
			VideoEncoder: "libvpx-vp9",
			AudioEncoder: "libopus",
			VideoOptions: map[string]string{
				"crf": "32",
				"b:v": "0",
			},
			AudioOptions: map[string]string{"b:a": "128k"},
		},
		{
			ID:           "audio-mp3",
			Name:         "MP3 audio",
			Container:    "mp3",
			AudioEncoder: "libmp3lame",
			AudioOptions: map[string]string{"b:a": "192k"},
		},
		{
			ID:           "audio-aac",
			Name:         "AAC audio",
			Container:    "adts",
			AudioEncoder: "aac",
			AudioOptions: map[string]string{"b:a": "192k"},
		},
		{
			ID:           "audio-flac",
			Name:         "FLAC audio",
			Container:    "flac",
			AudioEncoder: "flac",
		},
	}
	profiles := make([]config.Profile, 0, len(candidates))
	for _, candidate := range candidates {
		if profileSupported(candidate, capabilities) {
			profiles = append(profiles, candidate)
		}
	}
	return profiles
}

func profileSupported(profile config.Profile, capabilities ffmpeg.Capabilities) bool {
	if !containsString(capabilities.Containers, profile.Container) {
		return false
	}
	videoEnc := strings.TrimSpace(profile.VideoEncoder)
	audioEnc := strings.TrimSpace(profile.AudioEncoder)
	if videoEnc != "" && videoEnc != "copy" && !containsEncoder(capabilities.VideoEncoders, videoEnc) {
		return false
	}
	if audioEnc != "" && audioEnc != "copy" && !containsEncoder(capabilities.AudioEncoders, audioEnc) {
		return false
	}
	return videoEnc != "" || audioEnc != ""
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func containsEncoder(values []ffmpeg.CodecCapability, want string) bool {
	for _, value := range values {
		if value.Name == want {
			return true
		}
	}
	return false
}

func (a *App) ListFonts() ([]string, error) {
	fonts, err := platform.ListFonts()
	if err != nil {
		return nil, err
	}
	if fonts == nil {
		return []string{}, nil
	}
	return fonts, nil
}

func (a *App) GetCapabilities() (ffmpeg.Capabilities, error) {
	engine, _, err := a.runtimeComponents()
	if err != nil {
		return ffmpeg.Capabilities{}, err
	}
	return engine.Capabilities(a.baseContext())
}

func (a *App) GetCurrentVersion() string { return version }

func (a *App) CheckForUpdate() (update.Release, error) {
	if err := a.validRuntime(); err != nil {
		return update.Release{}, err
	}
	a.settingsMu.Lock()
	settings := a.settings
	a.settingsMu.Unlock()
	repository := githubRepository
	if repository == "" {
		repository = strings.TrimSpace(os.Getenv("CONVERTGO_GITHUB_REPOSITORY"))
	}
	if repository == "" {
		return update.Release{}, errors.New("updates are unconfigured: this build has no GitHub repository setting")
	}
	source := update.UpdateSource{Kind: update.SourceGitHub}
	if settings.UpdateSource == "mirror" {
		source = update.UpdateSource{Kind: update.SourceMirror, MirrorURL: settings.UpdateMirrorURL}
	}
	return a.callUpdateCheck(a.baseContext(), repository, source)
}

func (a *App) DownloadUpdate(requestedVersion string) (string, error) {
	if strings.TrimSpace(requestedVersion) == "" {
		return "", errors.New("requested update version is required")
	}
	release, err := a.CheckForUpdate()
	if err != nil {
		return "", err
	}
	if release.Version != requestedVersion {
		return "", errors.New("requested update is no longer the latest verified release; check again")
	}
	current := strings.TrimSpace(a.GetCurrentVersion())
	if current != "dev" {
		cmp, ok := compareSemver(release.Version, current)
		if !ok {
			return "", fmt.Errorf("cannot verify update version %q against current version %q", release.Version, current)
		}
		if cmp <= 0 {
			return "", fmt.Errorf("release %s is not newer than current version %s", release.Version, current)
		}
	}

	target := update.CurrentTarget()
	var asset *update.Asset
	for i := range release.Assets {
		if release.Assets[i].OS == target.OS && release.Assets[i].Arch == target.Arch {
			if asset != nil {
				return "", fmt.Errorf("latest release has duplicate packages for %s/%s", target.OS, target.Arch)
			}
			asset = &release.Assets[i]
		}
	}
	if asset == nil {
		return "", fmt.Errorf("latest release has no package for %s/%s", target.OS, target.Arch)
	}
	if asset.Filename == "" || asset.Filename == "." || asset.Filename == ".." ||
		strings.ContainsAny(asset.Filename, `/\`) || strings.ContainsRune(asset.Filename, 0) {
		return "", errors.New("verified update filename is invalid")
	}
	filename := filepath.Base(asset.Filename)
	if filename == "" || filename == "." || filename == ".." || filename == string(filepath.Separator) {
		return "", errors.New("verified update filename is invalid")
	}
	if strings.ContainsAny(release.Version, `/\`) || strings.ContainsRune(release.Version, 0) {
		return "", errors.New("verified update version is invalid")
	}

	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate local update cache: %w", err)
	}
	dir := filepath.Join(cache, "ConvertGo", "updates")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create local update cache: %w", err)
	}
	destination := filepath.Join(dir, release.Version+"-"+filename)
	if err := a.callUpdateDownload(a.baseContext(), release, target, destination); err != nil {
		return "", err
	}
	if err := a.callOpenFile(destination); err != nil {
		return destination, fmt.Errorf("verified update downloaded to %q but could not be opened: %w", destination, err)
	}
	return destination, nil
}

type semverVersion struct {
	major      uint64
	minor      uint64
	patch      uint64
	prerelease []string
}

func parseSemver(raw string) (semverVersion, bool) {
	m := semverPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return semverVersion{}, false
	}
	major, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return semverVersion{}, false
	}
	minor, err := strconv.ParseUint(m[2], 10, 64)
	if err != nil {
		return semverVersion{}, false
	}
	patch, err := strconv.ParseUint(m[3], 10, 64)
	if err != nil {
		return semverVersion{}, false
	}
	var pre []string
	if m[4] != "" {
		pre = strings.Split(m[4], ".")
		for _, id := range pre {
			if id == "" {
				return semverVersion{}, false
			}
		}
	}
	return semverVersion{major: major, minor: minor, patch: patch, prerelease: pre}, true
}

func compareSemver(leftRaw, rightRaw string) (int, bool) {
	left, ok := parseSemver(leftRaw)
	if !ok {
		return 0, false
	}
	right, ok := parseSemver(rightRaw)
	if !ok {
		return 0, false
	}
	if left.major != right.major {
		if left.major > right.major {
			return 1, true
		}
		return -1, true
	}
	if left.minor != right.minor {
		if left.minor > right.minor {
			return 1, true
		}
		return -1, true
	}
	if left.patch != right.patch {
		if left.patch > right.patch {
			return 1, true
		}
		return -1, true
	}
	if len(left.prerelease) == 0 && len(right.prerelease) == 0 {
		return 0, true
	}
	if len(left.prerelease) == 0 {
		return 1, true
	}
	if len(right.prerelease) == 0 {
		return -1, true
	}
	limit := max(len(left.prerelease), len(right.prerelease))
	for i := 0; i < limit; i++ {
		if i >= len(left.prerelease) {
			return -1, true
		}
		if i >= len(right.prerelease) {
			return 1, true
		}
		a, b := left.prerelease[i], right.prerelease[i]
		if a == b {
			continue
		}
		aNum, bNum := isASCIIDigits(a), isASCIIDigits(b)
		if aNum && bNum {
			if cmp := compareNumericStrings(a, b); cmp != 0 {
				return cmp, true
			}
			continue
		}
		if aNum != bNum {
			if aNum {
				return -1, true
			}
			return 1, true
		}
		return strings.Compare(a, b), true
	}
	return 0, true
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareNumericStrings(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func (a *App) onJobChanged(job model.Job) {
	a.emit("job:changed", job)
	if job.State == model.JobRunning {
		a.acquireSleepInhibitor(job.ID)
		return
	}
	a.finishSleepJob(job.ID)
}

func (a *App) onJobProgress(jobID string, progress model.Progress) {
	a.emit("job:progress", jobProgressEvent{JobID: jobID, Progress: progress})
}

type SleepInhibitionStatus struct {
	Active bool   `json:"active"`
	Error  string `json:"error"`
}

func (a *App) GetSleepInhibitionStatus() SleepInhibitionStatus {
	a.sleepMu.Lock()
	defer a.sleepMu.Unlock()
	return SleepInhibitionStatus{Active: a.sleepRelease != nil, Error: a.sleepError}
}

func (a *App) sleepContext() (bool, context.Context) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	if a.shuttingDown || a.settingsErr != nil || !a.settings.PreventSleep {
		return false, nil
	}
	return true, a.ctx
}

func (a *App) acquireSleepInhibitor(jobID string) {
	a.sleepMu.Lock()
	if a.sleepJobs == nil {
		a.sleepJobs = make(map[string]bool)
	}
	a.sleepJobs[jobID] = true
	a.sleepMu.Unlock()

	a.ensureSleepInhibitor()
}

func (a *App) ensureSleepInhibitor() {
	prevent, baseCtx := a.sleepContext()
	if !prevent || baseCtx == nil || baseCtx.Err() != nil {
		return
	}

	a.sleepMu.Lock()
	if len(a.sleepJobs) == 0 || a.sleepRelease != nil || a.sleepAcquiring {
		a.sleepMu.Unlock()
		return
	}
	a.sleepGen++
	gen := a.sleepGen
	a.sleepAcquiring = true
	ctx, cancel := context.WithCancel(baseCtx)
	a.sleepCancel = cancel
	a.sleepMu.Unlock()

	release, err := a.callInhibitSleep(ctx)

	stillPrevent, latestCtx := a.sleepContext()
	ctxAlive := latestCtx != nil && latestCtx.Err() == nil

	a.sleepMu.Lock()
	stale := a.sleepGen != gen || len(a.sleepJobs) == 0 || !stillPrevent || !ctxAlive
	if stale {
		if a.sleepGen == gen {
			a.sleepAcquiring = false
			a.sleepCancel = nil
		}
		a.sleepMu.Unlock()
		cancel()
		if release != nil {
			release()
		}
		return
	}
	a.sleepAcquiring = false
	if err != nil {
		a.sleepCancel = nil
		a.sleepError = err.Error()
		a.sleepMu.Unlock()
		cancel()
		a.emit(sleepStatusEvent, SleepInhibitionStatus{Active: false, Error: err.Error()})
		return
	}
	a.sleepError = ""
	a.sleepRelease = release
	a.sleepMu.Unlock()
	a.emit(sleepStatusEvent, SleepInhibitionStatus{Active: true, Error: ""})
}

func (a *App) finishSleepJob(jobID string) {
	a.sleepMu.Lock()
	if !a.sleepJobs[jobID] {
		a.sleepMu.Unlock()
		return
	}
	delete(a.sleepJobs, jobID)
	if len(a.sleepJobs) != 0 {
		a.sleepMu.Unlock()
		return
	}
	a.sleepGen++
	hadState := a.sleepRelease != nil || a.sleepError != "" || a.sleepAcquiring
	release, cancel := a.sleepRelease, a.sleepCancel
	a.sleepRelease, a.sleepCancel, a.sleepError = nil, nil, ""
	a.sleepAcquiring = false
	a.sleepMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if release != nil {
		release()
	}
	if hadState {
		a.emit(sleepStatusEvent, SleepInhibitionStatus{Active: false, Error: ""})
	}
}

func (a *App) updateSleepPreference(enabled bool) {
	if enabled {
		a.sleepMu.Lock()
		hasRunning := len(a.sleepJobs) > 0
		a.sleepMu.Unlock()
		if hasRunning {
			a.ensureSleepInhibitor()
		}
		return
	}

	a.sleepMu.Lock()
	a.sleepGen++
	release, cancel := a.sleepRelease, a.sleepCancel
	a.sleepRelease, a.sleepCancel, a.sleepError = nil, nil, ""
	a.sleepAcquiring = false
	a.sleepMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if release != nil {
		release()
	}
	a.emit(sleepStatusEvent, SleepInhibitionStatus{Active: false, Error: ""})
}

func (a *App) releaseSleepInhibitor() {
	a.sleepMu.Lock()
	a.sleepGen++
	clear(a.sleepJobs)
	release, cancel := a.sleepRelease, a.sleepCancel
	a.sleepRelease, a.sleepCancel, a.sleepError = nil, nil, ""
	a.sleepAcquiring = false
	a.sleepMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if release != nil {
		release()
	}
}

func (a *App) emit(event string, data ...any) {
	ctx := a.context()
	if ctx == nil {
		return
	}
	if a.emitEvent != nil {
		a.emitEvent(event, data...)
		return
	}
	wailsruntime.EventsEmit(ctx, event, data...)
}

func (a *App) callInhibitSleep(ctx context.Context) (func(), error) {
	if a.inhibitSleep != nil {
		return a.inhibitSleep(ctx)
	}
	return platform.InhibitSleep(ctx)
}

func (a *App) callMessageDialog(ctx context.Context, opts wailsruntime.MessageDialogOptions) (string, error) {
	if a.messageDialog != nil {
		return a.messageDialog(ctx, opts)
	}
	return wailsruntime.MessageDialog(ctx, opts)
}

func (a *App) callOpenMultipleDialog(ctx context.Context, opts wailsruntime.OpenDialogOptions) ([]string, error) {
	if a.openMultipleDialog != nil {
		return a.openMultipleDialog(ctx, opts)
	}
	return wailsruntime.OpenMultipleFilesDialog(ctx, opts)
}

func (a *App) callOpenFileDialog(ctx context.Context, opts wailsruntime.OpenDialogOptions) (string, error) {
	if a.openFileDialog != nil {
		return a.openFileDialog(ctx, opts)
	}
	return wailsruntime.OpenFileDialog(ctx, opts)
}

func (a *App) callOpenDirDialog(ctx context.Context, opts wailsruntime.OpenDialogOptions) (string, error) {
	if a.openDirDialog != nil {
		return a.openDirDialog(ctx, opts)
	}
	return wailsruntime.OpenDirectoryDialog(ctx, opts)
}

func (a *App) callSaveFileDialog(ctx context.Context, opts wailsruntime.SaveDialogOptions) (string, error) {
	if a.saveFileDialog != nil {
		return a.saveFileDialog(ctx, opts)
	}
	return wailsruntime.SaveFileDialog(ctx, opts)
}

func (a *App) callOnFileDrop(ctx context.Context, cb func(x, y int, paths []string)) {
	if a.registerFileDrop != nil {
		a.registerFileDrop(ctx, cb)
		return
	}
	wailsruntime.OnFileDrop(ctx, cb)
}

func (a *App) callOnFileDropOff(ctx context.Context) {
	if a.unregisterFileDrop != nil {
		a.unregisterFileDrop(ctx)
		return
	}
	wailsruntime.OnFileDropOff(ctx)
}

func (a *App) callOpenFile(path string) error {
	if a.openFile != nil {
		return a.openFile(path)
	}
	return platform.OpenFile(path)
}

func (a *App) callRevealInFolder(path string) error {
	if a.revealInFolder != nil {
		return a.revealInFolder(path)
	}
	return platform.RevealInFolder(path)
}

func (a *App) callUpdateCheck(ctx context.Context, repository string, source update.UpdateSource) (update.Release, error) {
	if a.updateCheck != nil {
		return a.updateCheck(ctx, repository, source)
	}
	return update.Check(ctx, repository, source)
}

func (a *App) callUpdateDownload(ctx context.Context, release update.Release, target update.RuntimeTarget, dst string) error {
	if a.updateDownload != nil {
		return a.updateDownload(ctx, release, target, dst)
	}
	return update.Download(ctx, release, target, dst)
}
