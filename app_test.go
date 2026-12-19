package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ConvertGo/internal/config"
	"ConvertGo/internal/ffmpeg"
	"ConvertGo/internal/jobs"
	"ConvertGo/internal/model"
	"ConvertGo/internal/update"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func isolateConfigAndCache(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("APPDATA", root)
	t.Setenv("LOCALAPPDATA", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	return root
}

func configFilePath(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "ConvertGo", name)
}

func writeFakeFFmpegSuite(t *testing.T, dir string, encodeBehavior string) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake shell ffmpeg helper requires POSIX sh")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if encodeBehavior == "" {
		encodeBehavior = `
out=""
for arg in "$@"; do
  out="$arg"
done
printf "frame=1\nout_time_us=1000000\nspeed=1.0x\nprogress=end\n"
printf "encoded" > "$out"
`
	}
	ffmpegScript := `#!/bin/sh
case "$*" in
  *"-encoders"*)
    printf " ------\n"
    printf " V..... libx264 H.264\n"
    printf " V..... libx265 HEVC\n"
    printf " V..... libvpx-vp9 VP9\n"
    printf " A..... aac AAC\n"
    printf " A..... libopus Opus\n"
    printf " A..... libmp3lame MP3\n"
    printf " A..... flac FLAC\n"
    exit 0
    ;;
  *"-muxers"*)
    printf " --\n"
    printf "  E mp4 MP4\n"
    printf "  E matroska Matroska\n"
    printf "  E webm WebM\n"
    printf "  E mp3 MP3\n"
    printf "  E adts ADTS\n"
    printf "  E flac FLAC\n"
    exit 0
    ;;
  *"-decoders"*)
    printf " ------\n"
    printf " V..... h264 H.264\n"
    exit 0
    ;;
  *"-filters"*)
    printf " ...\n"
    printf " ... subtitles V->V\n"
    exit 0
    ;;
  *"-hwaccels"*)
    printf "Hardware acceleration methods:\n"
    exit 0
    ;;
esac
` + encodeBehavior + "\nexit 0\n"

	ffprobeScript := `#!/bin/sh
case "$*" in
  *"-version"*)
    printf "ffprobe version fake-1.0\n"
    exit 0
    ;;
esac
printf '{"format":{"format_name":"mp4","duration":"2.0"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":180,"r_frame_rate":"30/1"},{"index":1,"codec_type":"audio","codec_name":"aac","sample_rate":"48000","channels":2}]}\n'
exit 0
`
	ffmpegPath := filepath.Join(dir, "ffmpeg")
	ffprobePath := filepath.Join(dir, "ffprobe")
	if err := os.WriteFile(ffmpegPath, []byte(ffmpegScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ffprobePath, []byte(ffprobeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return ffmpegPath, ffprobePath
}

func newTestApp(t *testing.T, ffmpegPath string) *App {
	t.Helper()
	isolateConfigAndCache(t)
	settings := config.DefaultSettings()
	settings.FFmpegPath = ffmpegPath
	if err := config.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.emitEvent = func(string, ...any) {}
	app.registerFileDrop = func(context.Context, func(int, int, []string)) {}
	app.unregisterFileDrop = func(context.Context) {}
	app.inhibitSleep = func(context.Context) (func(), error) { return func() {}, nil }
	app.startup(context.Background())
	t.Cleanup(func() { app.shutdown(context.Background()) })
	return app
}

func waitForAppJobState(t *testing.T, app *App, jobID string, want ...model.JobState) model.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, job := range app.GetJobs() {
			if job.ID != jobID {
				continue
			}
			for _, w := range want {
				if job.State == w {
					return job
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for job %s to reach %v; jobs=%+v", jobID, want, app.GetJobs())
	return model.Job{}
}

func TestGetSettingsRecoversAfterExternalRepair(t *testing.T) {
	isolateConfigAndCache(t)
	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin"), "")

	settingsPath := configFilePath(t, "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"locale":`), 0o600); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.emitEvent = func(string, ...any) {}
	app.registerFileDrop = func(context.Context, func(int, int, []string)) {}
	app.unregisterFileDrop = func(context.Context) {}
	app.startup(context.Background())
	defer app.shutdown(context.Background())

	if _, err := app.GetSettings(); err == nil {
		t.Fatal("expected initial GetSettings error for corrupted settings.json")
	}
	if err := app.validRuntime(); err == nil {
		t.Fatal("expected runtime error while settings are broken")
	}

	repaired := config.DefaultSettings()
	repaired.Locale = "en-US"
	repaired.Theme = "dark"
	repaired.FFmpegPath = ffmpegPath
	data, err := json.Marshal(repaired)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := app.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings recovery failed: %v", err)
	}
	if got.Locale != "en-US" || got.Theme != "dark" || got.FFmpegPath != ffmpegPath {
		t.Fatalf("recovered settings mismatch: %+v", got)
	}
	if err := app.validRuntime(); err != nil {
		t.Fatalf("runtime should be valid after GetSettings recovery: %v", err)
	}
	if _, err := app.GetCapabilities(); err != nil {
		t.Fatalf("GetCapabilities after recovery failed: %v", err)
	}
}

func TestSaveSettingsRepairsStartupErrorAndValidatesFFprobe(t *testing.T) {
	isolateConfigAndCache(t)
	goodFFmpeg, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "good"), "")

	// Write semantically invalid settings (missing ffmpeg_path) so startup fails with manager == nil.
	settingsPath := configFilePath(t, "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := config.DefaultSettings()
	broken.FFmpegPath = filepath.Join(t.TempDir(), "does-not-exist-ffmpeg")
	data, err := json.Marshal(broken)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	app := NewApp()
	app.emitEvent = func(string, ...any) {}
	app.registerFileDrop = func(context.Context, func(int, int, []string)) {}
	app.unregisterFileDrop = func(context.Context) {}
	app.startup(context.Background())
	defer app.shutdown(context.Background())

	if _, err := app.GetSettings(); err == nil {
		t.Fatal("expected startup settingsErr")
	}

	// Missing sibling ffprobe must be rejected.
	noProbeDir := filepath.Join(t.TempDir(), "noprobe")
	noProbeFFmpeg, noProbeFFprobe := writeFakeFFmpegSuite(t, noProbeDir, "")
	if err := os.Remove(noProbeFFprobe); err != nil {
		t.Fatal(err)
	}
	badCandidate := config.DefaultSettings()
	badCandidate.FFmpegPath = noProbeFFmpeg
	if err := app.SaveSettings(badCandidate); err == nil || !strings.Contains(err.Error(), "ffprobe") {
		t.Fatalf("expected missing ffprobe error, got: %v", err)
	}

	// Failing sibling ffprobe (-version exits 1) must be rejected.
	failProbeDir := filepath.Join(t.TempDir(), "failprobe")
	failProbeFFmpeg, failProbeFFprobe := writeFakeFFmpegSuite(t, failProbeDir, "")
	if err := os.WriteFile(failProbeFFprobe, []byte("#!/bin/sh\necho broken >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	badCandidate.FFmpegPath = failProbeFFmpeg
	if err := app.SaveSettings(badCandidate); err == nil || !strings.Contains(err.Error(), "ffprobe") {
		t.Fatalf("expected failing ffprobe error, got: %v", err)
	}

	// Directory named ffprobe must be rejected.
	dirProbeDir := filepath.Join(t.TempDir(), "dirprobe")
	dirProbeFFmpeg, dirProbeFFprobe := writeFakeFFmpegSuite(t, dirProbeDir, "")
	if err := os.Remove(dirProbeFFprobe); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dirProbeFFprobe, 0o755); err != nil {
		t.Fatal(err)
	}
	badCandidate.FFmpegPath = dirProbeFFmpeg
	if err := app.SaveSettings(badCandidate); err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("expected directory ffprobe error, got: %v", err)
	}

	// Repair with valid FFmpeg + sibling ffprobe AND empty FontFamily == "".
	fixed := config.DefaultSettings()
	fixed.FFmpegPath = goodFFmpeg
	fixed.FontFamily = ""
	fixed.Theme = "dark"
	if err := app.SaveSettings(fixed); err != nil {
		t.Fatalf("SaveSettings startup repair failed: %v", err)
	}

	got, err := app.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after SaveSettings repair failed: %v", err)
	}
	if got.FFmpegPath != goodFFmpeg || got.FontFamily != "" || got.Theme != "dark" {
		t.Fatalf("unexpected repaired settings: %+v", got)
	}
	if err := app.validRuntime(); err != nil {
		t.Fatalf("expected initialized engine/manager after repair: %v", err)
	}
}

func TestSaveSettingsDoesNotBlockReadsDuringProbeAndRollsBackOnActiveJob(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script helper")
	}
	gateFile := filepath.Join(t.TempDir(), "release-encode")
	blockEncode := fmt.Sprintf(`
out=""
for arg in "$@"; do
  out="$arg"
done
printf "frame=1\nout_time_us=100000\nspeed=1.0x\nprogress=continue\n"
while [ ! -f %q ]; do
  sleep 0.02
done
printf "encoded" > "$out"
`, gateFile)
	ffmpeg1, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin1"), blockEncode)

	// Second ffmpeg sleeps briefly on -encoders so we can verify settingsMu isn't held during probe.
	slowDir := filepath.Join(t.TempDir(), "bin2")
	ffmpeg2, _ := writeFakeFFmpegSuite(t, slowDir, "")
	raw, err := os.ReadFile(ffmpeg2)
	if err != nil {
		t.Fatal(err)
	}
	slowScript := strings.Replace(string(raw), `*"-encoders"*)`, `*"-encoders"*)\n    sleep 0.15`, 1)
	if err := os.WriteFile(ffmpeg2, []byte(slowScript), 0o755); err != nil {
		t.Fatal(err)
	}

	app := newTestApp(t, ffmpeg1)
	input := filepath.Join(t.TempDir(), "in.mp4")
	output := filepath.Join(t.TempDir(), "out.mp4")
	if err := os.WriteFile(input, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	job, err := app.AddJob(model.JobSpec{
		Inputs:     []string{input},
		OutputPath: output,
		Profile:    config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForAppJobState(t, app, job.ID, model.JobRunning)

	// Attempt SaveSettings changing FFmpegPath while job is active:
	// 1. GetJobs/GetSettings/hasActiveJobs must stay responsive during probe.
	// 2. manager.SetEngine must reject the change and roll back settings.json cleanly.
	updated, err := app.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	updated.FFmpegPath = ffmpeg2
	updated.Theme = "dark"

	saveDone := make(chan error, 1)
	go func() {
		saveDone <- app.SaveSettings(updated)
	}()

	time.Sleep(30 * time.Millisecond)
	readDone := make(chan struct{})
	go func() {
		_ = app.GetJobs()
		_, _ = app.GetSettings()
		_ = app.hasActiveJobs()
		close(readDone)
	}()
	select {
	case <-readDone:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("settingsMu was held across FFmpeg probing in SaveSettings")
	}

	saveErr := <-saveDone
	if saveErr == nil || !strings.Contains(saveErr.Error(), "active") {
		t.Fatalf("expected active-job SetEngine error, got: %v", saveErr)
	}

	// Verify in-memory and on-disk settings rolled back to ffmpeg1.
	current, err := app.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings after rollback failed: %v", err)
	}
	if current.FFmpegPath != ffmpeg1 {
		t.Fatalf("in-memory FFmpegPath = %q, want %q", current.FFmpegPath, ffmpeg1)
	}
	diskSettings, err := config.LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings after rollback failed: %v", err)
	}
	if diskSettings.FFmpegPath != ffmpeg1 {
		t.Fatalf("disk FFmpegPath = %q, want %q", diskSettings.FFmpegPath, ffmpeg1)
	}

	// Unblock and finish job cleanly.
	_ = os.WriteFile(gateFile, []byte("go"), 0o600)
	waitForAppJobState(t, app, job.ID, model.JobCompleted)

	// Reject MaxConcurrentJobs exceeding logical CPUs.
	tooMany := current
	tooMany.MaxConcurrentJobs = app.GetMaxConcurrency() + 1
	if err := app.SaveSettings(tooMany); err == nil {
		t.Fatal("expected error for MaxConcurrentJobs > logical CPUs")
	}
}

func TestBundledFFmpegPathsSymlinkAndError(t *testing.T) {
	orig := executablePath
	t.Cleanup(func() { executablePath = orig })

	// Error from os.Executable must NOT fall back to bare PATH names.
	executablePath = func() (string, error) {
		return "", errors.New("exe lookup failed")
	}
	ff, fp, err := bundledFFmpegPaths()
	if err == nil || ff != "" || fp != "" {
		t.Fatalf("expected error with empty paths, got ff=%q fp=%q err=%v", ff, fp, err)
	}

	// Symlinked executable should resolve to real directory.
	root := t.TempDir()
	realDir := filepath.Join(root, "real-app")
	linkDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realExe := filepath.Join(realDir, "ConvertGo")
	if err := os.WriteFile(realExe, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkExe := filepath.Join(linkDir, "ConvertGo")
	if err := os.Symlink(realExe, linkExe); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	resolvedRealDir, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}

	executablePath = func() (string, error) { return linkExe, nil }
	ff, fp, err = bundledFFmpegPaths()
	if err != nil {
		t.Fatalf("bundledFFmpegPaths symlink error: %v", err)
	}
	wantRoot := filepath.Join(resolvedRealDir, "resources", "ffmpeg", runtime.GOOS+"-"+runtime.GOARCH)
	if ff != filepath.Join(wantRoot, executableName("ffmpeg")) || fp != filepath.Join(wantRoot, executableName("ffprobe")) {
		t.Fatalf("got (%q, %q), want under %q", ff, fp, wantRoot)
	}

	// Non-existent path where EvalSymlinks fails should fall back cleanly to the given executable path.
	ghostExe := filepath.Join(root, "ghost", "ConvertGo")
	executablePath = func() (string, error) { return ghostExe, nil }
	ff, fp, err = bundledFFmpegPaths()
	if err != nil {
		t.Fatalf("bundledFFmpegPaths ghost fallback error: %v", err)
	}
	wantGhost := filepath.Join(filepath.Dir(ghostExe), "resources", "ffmpeg", runtime.GOOS+"-"+runtime.GOARCH)
	if ff != filepath.Join(wantGhost, executableName("ffmpeg")) || fp != filepath.Join(wantGhost, executableName("ffprobe")) {
		t.Fatalf("got (%q, %q), want under %q", ff, fp, wantGhost)
	}
}

func TestBuiltInProfilesAndProfileSupported(t *testing.T) {
	caps := ffmpeg.Capabilities{
		Containers: []string{"mp4", "webm", "mp3", "adts", "flac", "matroska"},
		VideoEncoders: []ffmpeg.CodecCapability{
			{Name: "libx264", Codec: "h264"},
			{Name: "libx265", Codec: "hevc"},
			{Name: "libvpx-vp9", Codec: "vp9"},
		},
		AudioEncoders: []ffmpeg.CodecCapability{
			{Name: "aac", Codec: "aac"},
			{Name: "libopus", Codec: "opus"},
			{Name: "libmp3lame", Codec: "mp3"},
			{Name: "flac", Codec: "flac"},
		},
	}

	profiles := builtInProfiles(caps)
	byID := make(map[string]config.Profile, len(profiles))
	for _, p := range profiles {
		byID[p.ID] = p
		if err := p.Validate(); err != nil {
			t.Errorf("built-in profile %s failed Validate(): %v", p.ID, err)
		}
		args, err := ffmpeg.BuildArgs(model.JobSpec{
			Inputs:     []string{"/tmp/in.mp4"},
			OutputPath: "/tmp/out." + p.Container,
			Profile:    p,
		})
		if err != nil || len(args) == 0 {
			t.Errorf("built-in profile %s failed BuildArgs(): args=%v err=%v", p.ID, args, err)
		}
	}

	if len(byID) != 6 {
		t.Fatalf("expected 6 built-in profiles, got %d: %+v", len(byID), byID)
	}

	vp9 := byID["webm-vp9-opus"]
	if vp9.VideoOptions["crf"] != "32" || vp9.VideoOptions["b:v"] != "0" {
		t.Fatalf("webm-vp9-opus VideoOptions = %+v, want crf=32 and b:v=0", vp9.VideoOptions)
	}
	h264 := byID["mp4-h264-aac"]
	if h264.VideoOptions["pix_fmt"] != "yuv420p" || h264.VideoOptions["movflags"] != "+faststart" {
		t.Fatalf("mp4-h264-aac VideoOptions = %+v, want pix_fmt=yuv420p and movflags=+faststart", h264.VideoOptions)
	}
	hevc := byID["mp4-hevc-aac"]
	if hevc.VideoOptions["pix_fmt"] != "yuv420p" || hevc.VideoOptions["movflags"] != "+faststart" || hevc.VideoOptions["tag:v"] != "hvc1" {
		t.Fatalf("mp4-hevc-aac VideoOptions = %+v, want pix_fmt=yuv420p, movflags=+faststart, tag:v=hvc1", hevc.VideoOptions)
	}

	// profileSupported must accept "copy" for video, audio, or both.
	if !profileSupported(config.Profile{ID: "remux", Name: "Remux", Container: "mp4", VideoEncoder: "copy", AudioEncoder: "copy"}, caps) {
		t.Fatal("expected copy/copy profile to be supported")
	}
	if !profileSupported(config.Profile{ID: "vcopy", Name: "VCopy", Container: "mp4", VideoEncoder: "copy", AudioEncoder: "aac"}, caps) {
		t.Fatal("expected video copy + aac profile to be supported")
	}
	if !profileSupported(config.Profile{ID: "acopy", Name: "ACopy", Container: "matroska", VideoEncoder: "libx264", AudioEncoder: "copy"}, caps) {
		t.Fatal("expected libx264 + audio copy profile to be supported")
	}
	if profileSupported(config.Profile{ID: "empty", Name: "Empty", Container: "mp4"}, caps) {
		t.Fatal("expected empty encoders profile to be unsupported")
	}
	if profileSupported(config.Profile{ID: "bad-enc", Name: "Bad", Container: "mp4", VideoEncoder: "nonexistent"}, caps) {
		t.Fatal("expected unsupported encoder to be rejected")
	}
}

func TestSaveDeleteAndConcurrentProfiles(t *testing.T) {
	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin"), "")
	app := newTestApp(t, ffmpegPath)

	// Built-in IDs must be rejected in both SaveProfile and DeleteProfile.
	for id := range builtInProfileIDs {
		p := config.Profile{ID: id, Name: "Override", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"}
		if err := app.SaveProfile(p); err == nil {
			t.Errorf("SaveProfile should reject built-in ID %q", id)
		}
		if err := app.DeleteProfile(id); err == nil {
			t.Errorf("DeleteProfile should reject built-in ID %q", id)
		}
	}

	// Reserved encoder options must be rejected.
	badReserved := config.Profile{
		ID:           "custom-bad",
		Name:         "Bad",
		Container:    "mp4",
		VideoEncoder: "libx264",
		VideoOptions: map[string]string{"vcodec": "rawvideo"},
	}
	if err := app.SaveProfile(badReserved); err == nil {
		t.Fatal("SaveProfile should reject reserved option vcodec")
	}

	// Stream copy custom profile should succeed and appear in ListProfiles.
	remux := config.Profile{
		ID:           "custom-remux",
		Name:         "Fast Remux",
		Container:    "mp4",
		VideoEncoder: "copy",
		AudioEncoder: "copy",
	}
	if err := app.SaveProfile(remux); err != nil {
		t.Fatalf("SaveProfile(copy) failed: %v", err)
	}
	// Update existing profile.
	remux.Name = "Fast Remux v2"
	if err := app.SaveProfile(remux); err != nil {
		t.Fatalf("SaveProfile(update) failed: %v", err)
	}

	listed, err := app.ListProfiles()
	if err != nil {
		t.Fatalf("ListProfiles failed: %v", err)
	}
	foundRemux := false
	for _, p := range listed {
		if p.ID == "custom-remux" && p.Name == "Fast Remux v2" {
			foundRemux = true
		}
	}
	if !foundRemux {
		t.Fatalf("updated custom-remux not found in %+v", listed)
	}

	// Delete custom profile and confirm missing delete fails.
	if err := app.DeleteProfile("custom-remux"); err != nil {
		t.Fatalf("DeleteProfile failed: %v", err)
	}
	if err := app.DeleteProfile("custom-remux"); err == nil {
		t.Fatal("expected error deleting already-removed profile")
	}
	if err := app.DeleteProfile("  "); err == nil {
		t.Fatal("expected error deleting empty profile ID")
	}

	// Concurrent SaveProfile calls under -race must preserve all saved profiles without lost updates.
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			err := app.SaveProfile(config.Profile{
				ID:           fmt.Sprintf("custom-%d", idx),
				Name:         fmt.Sprintf("Custom %d", idx),
				Container:    "mp4",
				VideoEncoder: "copy",
				AudioEncoder: "aac",
			})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent SaveProfile error: %v", err)
	}

	saved, err := config.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != workers {
		t.Fatalf("expected %d persisted custom profiles after concurrent saves, got %d", workers, len(saved))
	}

	// Concurrent DeleteProfile calls under -race.
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = app.DeleteProfile(fmt.Sprintf("custom-%d", idx))
		}(i)
	}
	wg.Wait()
	saved, err = config.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 0 {
		t.Fatalf("expected 0 custom profiles after concurrent deletes, got %d", len(saved))
	}
}

func TestQueueLifecycleAndNoDeadlockWhileBusy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script helper")
	}
	gateFile := filepath.Join(t.TempDir(), "allow-finish")
	failFlag := filepath.Join(t.TempDir(), "fail-once")
	encodeScript := fmt.Sprintf(`
out=""
for arg in "$@"; do
  out="$arg"
done
printf "frame=1\nout_time_us=100000\nspeed=1.0x\nprogress=continue\n"
if [ -f %q ]; then
  rm -f %q
  echo "simulated failure" >&2
  exit 1
fi
while [ ! -f %q ]; do
  sleep 0.02
done
printf "frame=60\nout_time_us=2000000\nspeed=2.0x\nprogress=end\n"
printf "encoded" > "$out"
`, failFlag, failFlag, gateFile)

	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin"), encodeScript)
	app := newTestApp(t, ffmpegPath)

	if app.GetMaxConcurrency() != max(1, runtime.NumCPU()) {
		t.Fatalf("GetMaxConcurrency() = %d, want %d", app.GetMaxConcurrency(), max(1, runtime.NumCPU()))
	}

	mediaDir := t.TempDir()
	in1 := filepath.Join(mediaDir, "in1.mp4")
	in2 := filepath.Join(mediaDir, "in2.mp4")
	in3 := filepath.Join(mediaDir, "in3.mp4")
	for _, p := range []string{in1, in2, in3} {
		if err := os.WriteFile(p, []byte("source"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prof := config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"}

	// Job 1 blocks while running (max_concurrent_jobs = 1).
	j1, err := app.AddJob(model.JobSpec{Inputs: []string{in1}, OutputPath: filepath.Join(mediaDir, "out1.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	// StartQueue must be idempotent!
	if err := app.StartQueue(); err != nil {
		t.Fatalf("first StartQueue failed: %v", err)
	}
	if err := app.StartQueue(); err != nil {
		t.Fatalf("second StartQueue should be idempotent, got: %v", err)
	}
	waitForAppJobState(t, app, j1.ID, model.JobRunning)
	if !app.hasActiveJobs() {
		t.Fatal("expected hasActiveJobs() == true while j1 is running")
	}

	// Deadlock regression: while j1 holds the only process slot, AddJob + CancelJob + GetJobs must NOT block.
	opDone := make(chan error, 1)
	var j2 model.Job
	go func() {
		var addErr error
		j2, addErr = app.AddJob(model.JobSpec{Inputs: []string{in2}, OutputPath: filepath.Join(mediaDir, "out2.mp4"), Profile: prof})
		if addErr != nil {
			opDone <- addErr
			return
		}
		opDone <- app.CancelJob(j1.ID)
	}()
	select {
	case err := <-opDone:
		if err != nil {
			t.Fatalf("concurrent AddJob+CancelJob while busy failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("DEADLOCK detected: AddJob/CancelJob blocked while queue was busy")
	}
	waitForAppJobState(t, app, j1.ID, model.JobCancelled)
	waitForAppJobState(t, app, j2.ID, model.JobRunning)

	// CancelAllJobs stops j2 and any queued job.
	j3, err := app.AddJob(model.JobSpec{Inputs: []string{in3}, OutputPath: filepath.Join(mediaDir, "out3.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.CancelAllJobs(); err != nil {
		t.Fatalf("CancelAllJobs failed: %v", err)
	}
	waitForAppJobState(t, app, j2.ID, model.JobCancelled)
	waitForAppJobState(t, app, j3.ID, model.JobCancelled)
	// The worker releases its slot after publishing the cancelled state.
	deadline := time.Now().Add(5 * time.Second)
	for app.hasActiveJobs() {
		if time.Now().After(deadline) {
			t.Fatal("queue did not become idle after CancelAllJobs")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// RetryJob on j1 with failFlag set -> fails -> retry again with gate released -> completes!
	if err := os.WriteFile(failFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	retried, err := app.RetryJob(j1.ID)
	if err != nil || retried.State != model.JobQueued {
		t.Fatalf("RetryJob(j1) = (%+v, %v)", retried, err)
	}
	waitForAppJobState(t, app, j1.ID, model.JobFailed)

	if err := os.WriteFile(gateFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.RetryJob(j1.ID); err != nil {
		t.Fatalf("second RetryJob(j1) failed: %v", err)
	}
	waitForAppJobState(t, app, j1.ID, model.JobCompleted)

	// ClearFinishedJobs removes all 3 terminal jobs (j1 completed, j2/j3 cancelled).
	removed, err := app.ClearFinishedJobs()
	if err != nil {
		t.Fatalf("ClearFinishedJobs failed: %v", err)
	}
	if removed != 3 {
		t.Fatalf("ClearFinishedJobs removed %d, want 3", removed)
	}
	if len(app.GetJobs()) != 0 {
		t.Fatalf("expected empty queue after ClearFinishedJobs, got %+v", app.GetJobs())
	}
}

func TestSelectDialogsRevealAndBeforeClose(t *testing.T) {
	// Verify selectFilesOptions per OS.
	darwinOpts := selectFilesOptions("darwin")
	if len(darwinOpts.Filters) != 0 {
		t.Fatalf("darwin SelectFiles must omit Filters to avoid UTType crash, got %+v", darwinOpts.Filters)
	}
	winOpts := selectFilesOptions("windows")
	if len(winOpts.Filters) != 2 || winOpts.Filters[1].Pattern != "*.*" {
		t.Fatalf("windows SelectFiles filters unexpected: %+v", winOpts.Filters)
	}
	linuxOpts := selectFilesOptions("linux")
	if len(linuxOpts.Filters) != 2 || !strings.Contains(linuxOpts.Filters[0].Pattern, "*.mp4") {
		t.Fatalf("linux SelectFiles filters unexpected: %+v", linuxOpts.Filters)
	}

	// Pre-startup calls fail safely.
	unstarted := NewApp()
	if _, err := unstarted.SelectFiles(); err == nil {
		t.Fatal("expected SelectFiles error before startup")
	}
	if _, err := unstarted.SelectFFmpegPath(); err == nil {
		t.Fatal("expected SelectFFmpegPath error before startup")
	}
	if _, err := unstarted.SelectOutputDirectory(); err == nil {
		t.Fatal("expected SelectOutputDirectory error before startup")
	}
	if _, err := unstarted.SelectOutputFile("", ""); err == nil {
		t.Fatal("expected SelectOutputFile error before startup")
	}

	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin"), "")
	app := newTestApp(t, ffmpegPath)

	// SelectFiles returns non-nil empty slice when cancelled (nil from Wails).
	app.openMultipleDialog = func(context.Context, wailsruntime.OpenDialogOptions) ([]string, error) {
		return nil, nil
	}
	paths, err := app.SelectFiles()
	if err != nil || paths == nil || len(paths) != 0 {
		t.Fatalf("SelectFiles cancel = (%#v, %v), want non-nil empty []string{}", paths, err)
	}

	// SelectOutputDirectory & SelectOutputFile sanitize invalid dir / path-traversal filename.
	app.openDirDialog = func(_ context.Context, opts wailsruntime.OpenDialogOptions) (string, error) {
		if !opts.CanCreateDirectories {
			t.Error("expected CanCreateDirectories = true")
		}
		return "/tmp/chosen", nil
	}
	dir, err := app.SelectOutputDirectory()
	if err != nil || dir != "/tmp/chosen" {
		t.Fatalf("SelectOutputDirectory = (%q, %v)", dir, err)
	}

	existingDir := t.TempDir()
	var capturedSave wailsruntime.SaveDialogOptions
	app.saveFileDialog = func(_ context.Context, opts wailsruntime.SaveDialogOptions) (string, error) {
		capturedSave = opts
		return filepath.Join(existingDir, "out.mp4"), nil
	}
	outPath, err := app.SelectOutputFile(filepath.Join(existingDir, "missing-subdir"), "../sub/out.mp4")
	if err != nil || outPath == "" {
		t.Fatalf("SelectOutputFile = (%q, %v)", outPath, err)
	}
	if capturedSave.DefaultDirectory != "" {
		t.Fatalf("expected missing DefaultDirectory sanitized to empty, got %q", capturedSave.DefaultDirectory)
	}
	if capturedSave.DefaultFilename != "out.mp4" {
		t.Fatalf("expected traversal DefaultFilename sanitized to basename, got %q", capturedSave.DefaultFilename)
	}
	_, _ = app.SelectOutputFile(existingDir, "clip.mp4")
	if capturedSave.DefaultDirectory != existingDir || capturedSave.DefaultFilename != "clip.mp4" {
		t.Fatalf("expected valid DefaultDirectory/DefaultFilename preserved, got %+v", capturedSave)
	}

	// RevealInFolder validation.
	var revealed string
	app.revealInFolder = func(path string) error {
		revealed = path
		return nil
	}
	if err := app.RevealInFolder(""); err == nil {
		t.Fatal("expected error for empty RevealInFolder path")
	}
	if err := app.RevealInFolder("https://example.com/a.mp4"); err == nil {
		t.Fatal("expected error for remote URL in RevealInFolder")
	}
	if err := app.RevealInFolder("file:///etc/passwd"); err == nil {
		t.Fatal("expected error for file:// URL in RevealInFolder")
	}
	localFile := filepath.Join(existingDir, "done.mp4")
	if err := app.RevealInFolder(localFile); err != nil || revealed != localFile {
		t.Fatalf("RevealInFolder local = (%q, %v)", revealed, err)
	}

	// Verify closeConfirmDialogOptions for zh-CN and en-US across darwin and non-darwin (and zero '%' chars).
	for _, locale := range []string{"zh-CN", "en-US"} {
		for _, goos := range []string{"darwin", "windows", "linux"} {
			opts, confirm := closeConfirmDialogOptions(locale, goos)
			if opts.Type != wailsruntime.QuestionDialog || opts.Title == "" || opts.Message == "" || confirm == "" {
				t.Fatalf("invalid dialog opts for (%s, %s): %+v confirm=%q", locale, goos, opts, confirm)
			}
			if strings.Contains(opts.Message, "%") {
				t.Fatalf("dialog message for (%s, %s) must not contain %% (GTK printf hazard): %q", locale, goos, opts.Message)
			}
		}
	}

	// beforeClose with no active jobs returns false immediately without prompting.
	dialogCalled := false
	app.messageDialog = func(context.Context, wailsruntime.MessageDialogOptions) (string, error) {
		dialogCalled = true
		return "No", nil
	}
	if app.beforeClose(context.Background()) {
		t.Fatal("beforeClose should allow close when no jobs are active")
	}
	if dialogCalled {
		t.Fatal("beforeClose should not show dialog when no jobs are active")
	}

	// beforeClose with an active job prompts and respects user's Yes/No choice.
	gateFile := filepath.Join(t.TempDir(), "close-gate")
	blockFFmpeg, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "block"), fmt.Sprintf(`
out=""
for arg in "$@"; do out="$arg"; done
while [ ! -f %q ]; do sleep 0.02; done
printf "ok" > "$out"
`, gateFile))
	busyApp := newTestApp(t, blockFFmpeg)
	in := filepath.Join(t.TempDir(), "in.mp4")
	_ = os.WriteFile(in, []byte("x"), 0o600)
	j, err := busyApp.AddJob(model.JobSpec{
		Inputs:     []string{in},
		OutputPath: filepath.Join(t.TempDir(), "out.mp4"),
		Profile:    config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := busyApp.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForAppJobState(t, busyApp, j.ID, model.JobRunning)

	busyApp.messageDialog = func(context.Context, wailsruntime.MessageDialogOptions) (string, error) {
		return "No", nil
	}
	if !busyApp.beforeClose(context.Background()) {
		t.Fatal("beforeClose must return true (prevent close) when user declines")
	}
	busyApp.messageDialog = func(context.Context, wailsruntime.MessageDialogOptions) (string, error) {
		return "", nil
	}
	if !busyApp.beforeClose(context.Background()) {
		t.Fatal("beforeClose must return true (prevent close) when dialog is dismissed")
	}
	busyApp.messageDialog = func(context.Context, wailsruntime.MessageDialogOptions) (string, error) {
		return "Yes", nil
	}
	if busyApp.beforeClose(context.Background()) {
		t.Fatal("beforeClose must return false (allow close) when user confirms")
	}
	_ = os.WriteFile(gateFile, []byte("go"), 0o600)
}

func TestSleepInhibitionStateMachineAndRaces(t *testing.T) {
	// 1. Nil-context safety: must not panic before startup.
	nilApp := NewApp()
	nilApp.onJobChanged(model.Job{ID: "j0", State: model.JobRunning})
	nilApp.onJobProgress("j0", model.Progress{Frame: 1})
	nilApp.finishSleepJob("j0")
	nilApp.updateSleepPreference(true)
	nilApp.updateSleepPreference(false)

	// 2. Unrelated JobQueued event must NOT clear sleepError.
	app := NewApp()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.ctx = ctx
	app.cancel = cancel
	app.settings = config.DefaultSettings()
	app.settings.PreventSleep = true

	var emittedMu sync.Mutex
	var events []SleepInhibitionStatus
	app.emitEvent = func(name string, data ...any) {
		if name == sleepStatusEvent && len(data) == 1 {
			if st, ok := data[0].(SleepInhibitionStatus); ok {
				emittedMu.Lock()
				events = append(events, st)
				emittedMu.Unlock()
			}
		}
	}
	app.inhibitSleep = func(context.Context) (func(), error) {
		return nil, errors.New("dbus unavailable")
	}

	app.onJobChanged(model.Job{ID: "running-1", State: model.JobRunning})
	if st := app.GetSleepInhibitionStatus(); st.Active || st.Error != "dbus unavailable" {
		t.Fatalf("unexpected sleep status after failure: %+v", st)
	}
	// Unrelated queued job must NOT clear sleepError.
	app.onJobChanged(model.Job{ID: "queued-2", State: model.JobQueued})
	if st := app.GetSleepInhibitionStatus(); st.Error != "dbus unavailable" {
		t.Fatalf("unrelated JobQueued cleared sleepError: %+v", st)
	}
	// Finishing the actual running job clears sleepError.
	app.onJobChanged(model.Job{ID: "running-1", State: model.JobCompleted})
	if st := app.GetSleepInhibitionStatus(); st.Active || st.Error != "" {
		t.Fatalf("sleepError should clear once running job completes: %+v", st)
	}

	// 3. Preference toggled OFF mid-acquire with slow inhibitSleep: zero inhibitor leak!
	inhibitStarted := make(chan struct{}, 1)
	inhibitUnblock := make(chan struct{})
	var leakedCount atomic.Int64
	var ctxCancelledMidAcquire atomic.Bool

	app.inhibitSleep = func(inhibitCtx context.Context) (func(), error) {
		select {
		case inhibitStarted <- struct{}{}:
		default:
		}
		<-inhibitUnblock
		if inhibitCtx.Err() != nil {
			ctxCancelledMidAcquire.Store(true)
		}
		leakedCount.Add(1)
		return func() { leakedCount.Add(-1) }, nil
	}

	doneAcquire := make(chan struct{})
	go func() {
		app.acquireSleepInhibitor("slow-1")
		close(doneAcquire)
	}()

	<-inhibitStarted
	// Toggle PreventSleep off while InhibitSleep is blocked!
	app.settingsMu.Lock()
	app.settings.PreventSleep = false
	app.settingsMu.Unlock()
	app.updateSleepPreference(false)

	close(inhibitUnblock)
	<-doneAcquire

	if !ctxCancelledMidAcquire.Load() {
		t.Error("expected in-flight InhibitSleep context to be cancelled when PreventSleep was turned off")
	}
	if leakedCount.Load() != 0 {
		t.Fatalf("inhibitor leaked after preference toggle mid-acquire: leaked=%d", leakedCount.Load())
	}
	if st := app.GetSleepInhibitionStatus(); st.Active {
		t.Fatalf("expected inactive sleep status, got %+v", st)
	}

	// 4. Concurrent stress test under -race: verify zero leaks and clean shutdown release.
	var acquired atomic.Int64
	var released atomic.Int64
	app.settingsMu.Lock()
	app.settings.PreventSleep = true
	app.settingsMu.Unlock()
	app.inhibitSleep = func(inhibitCtx context.Context) (func(), error) {
		time.Sleep(2 * time.Millisecond)
		if inhibitCtx.Err() != nil {
			return nil, inhibitCtx.Err()
		}
		acquired.Add(1)
		var once sync.Once
		return func() { once.Do(func() { released.Add(1) }) }, nil
	}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			jobID := fmt.Sprintf("stress-%d", id)
			for range 15 {
				app.onJobChanged(model.Job{ID: jobID, State: model.JobRunning})
				app.onJobProgress(jobID, model.Progress{Frame: 10})
				app.onJobChanged(model.Job{ID: fmt.Sprintf("other-%d", id), State: model.JobQueued})
				_ = app.GetSleepInhibitionStatus()
				app.onJobChanged(model.Job{ID: jobID, State: model.JobCompleted})
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			enabled := i%2 == 0
			app.settingsMu.Lock()
			app.settings.PreventSleep = enabled
			app.settingsMu.Unlock()
			app.updateSleepPreference(enabled)
			time.Sleep(time.Millisecond)
		}
	}()
	wg.Wait()

	// Leave one job running and verify shutdown() cleanly releases everything.
	app.settingsMu.Lock()
	app.settings.PreventSleep = true
	app.settingsMu.Unlock()
	app.onJobChanged(model.Job{ID: "final-running", State: model.JobRunning})

	var dropOffCalled atomic.Int32
	app.settingsMu.Lock()
	app.fileDropRegistered = true
	app.settingsMu.Unlock()
	app.unregisterFileDrop = func(context.Context) { dropOffCalled.Add(1) }

	app.shutdown(context.Background())
	// Calling shutdown twice must be idempotent.
	app.shutdown(context.Background())

	if dropOffCalled.Load() != 1 {
		t.Fatalf("unregisterFileDrop called %d times, want 1", dropOffCalled.Load())
	}
	if acquired.Load() != released.Load() {
		t.Fatalf("sleep inhibitor leak detected: acquired=%d released=%d", acquired.Load(), released.Load())
	}
	if st := app.GetSleepInhibitionStatus(); st.Active {
		t.Fatalf("sleep inhibition still active after shutdown: %+v", st)
	}
}

func TestDownloadUpdateSemverGuardAndFilenameValidation(t *testing.T) {
	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin"), "")
	app := newTestApp(t, ffmpegPath)

	origVersion := version
	origRepo := githubRepository
	t.Cleanup(func() {
		version = origVersion
		githubRepository = origRepo
	})
	githubRepository = "LaokeQwQ/ConvertGo"

	target := update.CurrentTarget()
	makeRelease := func(ver, filename string) update.Release {
		return update.Release{
			Version: ver,
			Assets: []update.Asset{{
				OS:       target.OS,
				Arch:     target.Arch,
				Filename: filename,
			}},
		}
	}

	var downloadedDst string
	var openedPath string
	app.updateDownload = func(_ context.Context, _ update.Release, _ update.RuntimeTarget, dst string) error {
		downloadedDst = dst
		return os.WriteFile(dst, []byte("installer"), 0o600)
	}
	app.openFile = func(path string) error {
		openedPath = path
		return nil
	}

	// Non-dev build: reject downgrade and same-version attempts!
	version = "v1.2.0"
	for _, blocked := range []string{"v1.2.0", "v1.1.9", "v1.2.0-rc.1", "v0.9.9"} {
		app.updateCheck = func(context.Context, string, update.UpdateSource) (update.Release, error) {
			return makeRelease(blocked, "ConvertGo.tar.gz"), nil
		}
		if _, err := app.DownloadUpdate(blocked); err == nil || !strings.Contains(err.Error(), "not newer") {
			t.Fatalf("DownloadUpdate(%s) on %s should reject rollback/same-version, got: %v", blocked, version, err)
		}
	}

	// Non-dev build: reject unparseable version.
	app.updateCheck = func(context.Context, string, update.UpdateSource) (update.Release, error) {
		return makeRelease("invalid-ver", "ConvertGo.tar.gz"), nil
	}
	if _, err := app.DownloadUpdate("invalid-ver"); err == nil {
		t.Fatal("expected error for unparseable release version")
	}

	// Reject "." and ".." and path-traversal filenames.
	for _, badName := range []string{".", "..", "", "../escape.bin", "sub/escape.bin"} {
		app.updateCheck = func(context.Context, string, update.UpdateSource) (update.Release, error) {
			return makeRelease("v1.3.0", badName), nil
		}
		if _, err := app.DownloadUpdate("v1.3.0"); err == nil || !strings.Contains(err.Error(), "filename") {
			t.Fatalf("DownloadUpdate with bad filename %q should fail, got: %v", badName, err)
		}
	}

	// Reject version mismatch between requestedVersion and latest release.
	app.updateCheck = func(context.Context, string, update.UpdateSource) (update.Release, error) {
		return makeRelease("v1.3.0", "ConvertGo.tar.gz"), nil
	}
	if _, err := app.DownloadUpdate("v1.2.5"); err == nil {
		t.Fatal("expected error when requestedVersion does not match latest release")
	}

	// Non-dev build: accept genuine upgrade v1.2.0 -> v1.3.0 and open via platform hook.
	dst, err := app.DownloadUpdate("v1.3.0")
	if err != nil {
		t.Fatalf("DownloadUpdate(v1.3.0) failed: %v", err)
	}
	if dst != downloadedDst || dst != openedPath {
		t.Fatalf("dst=%q downloaded=%q opened=%q", dst, downloadedDst, openedPath)
	}
	if !strings.HasSuffix(dst, filepath.Join("ConvertGo", "updates", "v1.3.0-ConvertGo.tar.gz")) {
		t.Fatalf("unexpected destination path: %q", dst)
	}

	// "dev" build allows downloading any verified release version.
	version = "dev"
	app.updateCheck = func(context.Context, string, update.UpdateSource) (update.Release, error) {
		return makeRelease("v0.1.0", "ConvertGo-dev.tar.gz"), nil
	}
	if _, err := app.DownloadUpdate("v0.1.0"); err != nil {
		t.Fatalf("DownloadUpdate on dev build failed: %v", err)
	}

	// If openFile fails, return destination alongside error.
	app.openFile = func(string) error { return errors.New("opener failed") }
	dst, err = app.DownloadUpdate("v0.1.0")
	if err == nil || dst == "" || !strings.Contains(err.Error(), "could not be opened") {
		t.Fatalf("expected destination + open error, got (%q, %v)", dst, err)
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		left, right string
		wantCmp     int
		wantOK      bool
	}{
		{"v1.2.3", "v1.2.3", 0, true},
		{"1.2.3", "v1.2.3", 0, true},
		{"v1.2.4", "v1.2.3", 1, true},
		{"v1.2.3", "v1.2.4", -1, true},
		{"v1.10.0", "v1.2.0", 1, true},
		{"v2.0.0", "v1.9.9", 1, true},
		{"v1.0.0", "v1.0.0-rc.1", 1, true},
		{"v1.0.0-rc.1", "v1.0.0", -1, true},
		{"v1.0.0-rc.2", "v1.0.0-rc.10", -1, true},
		{"v1.0.0-1", "v1.0.0-alpha", -1, true},
		{"v1.0.0-alpha", "v1.0.0-alpha.1", -1, true},
		{"v1.0.0+build.1", "v1.0.0+build.2", 0, true},
		{"v1.0.0-rc..1", "v1.0.0", 0, false},
		{"dev", "v1.0.0", 0, false},
	}
	for _, tc := range cases {
		cmp, ok := compareSemver(tc.left, tc.right)
		if ok != tc.wantOK || cmp != tc.wantCmp {
			t.Errorf("compareSemver(%q, %q) = (%d, %v), want (%d, %v)", tc.left, tc.right, cmp, ok, tc.wantCmp, tc.wantOK)
		}
	}
}

func TestShutdownBeforeManagerFinishesIsSafe(t *testing.T) {
	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin"), "")
	app := newTestApp(t, ffmpegPath)

	// Verify shutdown cleanly stops active jobs and prevents subsequent SaveSettings/GetSettings corruption.
	eng, mgr, err := app.runtimeComponents()
	if err != nil || eng == nil || mgr == nil {
		t.Fatalf("runtimeComponents = (%v, %v, %v)", eng, mgr, err)
	}
	if _, err := jobs.NewManager(eng, 1, nil, nil); err != nil {
		t.Fatal(err)
	}
	app.shutdown(context.Background())
	if err := app.SaveSettings(config.DefaultSettings()); err == nil {
		t.Fatal("expected SaveSettings to fail after shutdown")
	}
}

func TestSaveSettingsWhileJobFinishesDoesNotLeakSleepInhibitor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script helper")
	}

	// Part 1: Toggling PreventSleep false -> true while a job is running acquires the inhibitor,
	// toggling true -> false releases it while keeping sleepJobs tracked, toggling back to true
	// re-acquires it, and completing the job releases it cleanly with zero leaks.
	gateFile := filepath.Join(t.TempDir(), "sleep-gate")
	blockEncode := fmt.Sprintf(`
out=""
for arg in "$@"; do out="$arg"; done
printf "frame=1\nout_time_us=100000\nspeed=1.0x\nprogress=continue\n"
while [ ! -f %q ]; do sleep 0.01; done
printf "frame=30\nout_time_us=2000000\nspeed=2.0x\nprogress=end\n"
printf "encoded" > "$out"
`, gateFile)
	ffmpegBlock, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin-block"), blockEncode)
	app := newTestApp(t, ffmpegBlock)

	var acquired atomic.Int64
	var released atomic.Int64
	app.inhibitSleep = func(ctx context.Context) (func(), error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		acquired.Add(1)
		var once sync.Once
		return func() { once.Do(func() { released.Add(1) }) }, nil
	}

	mediaDir := t.TempDir()
	in := filepath.Join(mediaDir, "in.mp4")
	if err := os.WriteFile(in, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	prof := config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"}

	j1, err := app.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: filepath.Join(mediaDir, "out1.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.StartQueue(); err != nil {
		t.Fatal(err)
	}
	waitForAppJobState(t, app, j1.ID, model.JobRunning)
	// Wait briefly for ordered onJobChanged(running) to record j1 in sleepJobs.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		app.sleepMu.Lock()
		tracked := app.sleepJobs[j1.ID]
		app.sleepMu.Unlock()
		if tracked {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	settings, err := app.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.PreventSleep = true
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if !app.GetSleepInhibitionStatus().Active {
		t.Fatal("expected sleep inhibition to become active when PreventSleep turned on mid-job")
	}

	settings.PreventSleep = false
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if app.GetSleepInhibitionStatus().Active {
		t.Fatal("expected sleep inhibition to deactivate when PreventSleep turned off")
	}

	settings.PreventSleep = true
	if err := app.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if !app.GetSleepInhibitionStatus().Active {
		t.Fatal("expected sleep inhibition to re-activate when PreventSleep turned back on while job still running")
	}

	// Finish j1 and verify zero leaks and empty sleepJobs.
	if err := os.WriteFile(gateFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForAppJobState(t, app, j1.ID, model.JobCompleted)

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && app.GetSleepInhibitionStatus().Active {
		time.Sleep(5 * time.Millisecond)
	}
	if app.GetSleepInhibitionStatus().Active {
		t.Fatal("sleep inhibition remained active after job completed")
	}
	if acquired.Load() != released.Load() {
		t.Fatalf("inhibitor leak in Part 1: acquired=%d released=%d", acquired.Load(), released.Load())
	}

	// Part 2: Regression for stale GetJobs() snapshot race — concurrently hammer SaveSettings
	// (with PreventSleep=true) while fast jobs start and finish in rapid succession under -race.
	fastFFmpeg, _ := writeFakeFFmpegSuite(t, filepath.Join(t.TempDir(), "bin-fast"), `
out=""
for arg in "$@"; do out="$arg"; done
sleep 0.01
printf "frame=1\nout_time_us=1000000\nspeed=1.0x\nprogress=end\n"
printf "ok" > "$out"
`)
	fastApp := newTestApp(t, fastFFmpeg)
	var fastAcq, fastRel atomic.Int64
	fastApp.inhibitSleep = func(ctx context.Context) (func(), error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fastAcq.Add(1)
		var once sync.Once
		return func() { once.Do(func() { fastRel.Add(1) }) }, nil
	}
	fastSettings, err := fastApp.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	fastSettings.PreventSleep = true
	if err := fastApp.SaveSettings(fastSettings); err != nil {
		t.Fatal(err)
	}
	if err := fastApp.StartQueue(); err != nil {
		t.Fatal(err)
	}

	stopSaving := make(chan struct{})
	var saveWG sync.WaitGroup
	saveWG.Add(1)
	go func() {
		defer saveWG.Done()
		toggle := false
		for {
			select {
			case <-stopSaving:
				return
			default:
			}
			toggle = !toggle
			s := fastSettings
			if toggle {
				s.Theme = "dark"
			} else {
				s.Theme = "light"
			}
			s.PreventSleep = true
			_ = fastApp.SaveSettings(s)
			time.Sleep(2 * time.Millisecond)
		}
	}()

	jobIDs := make([]string, 0, 12)
	for i := range 12 {
		out := filepath.Join(mediaDir, fmt.Sprintf("fast-out-%d.mp4", i))
		j, err := fastApp.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: out, Profile: prof})
		if err != nil {
			t.Fatal(err)
		}
		jobIDs = append(jobIDs, j.ID)
	}
	for _, id := range jobIDs {
		waitForAppJobState(t, fastApp, id, model.JobCompleted)
	}
	close(stopSaving)
	saveWG.Wait()

	// Wait briefly for the final ordered job:changed event to finish releasing sleep inhibition.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fastApp.sleepMu.Lock()
		nJobs := len(fastApp.sleepJobs)
		active := fastApp.sleepRelease != nil
		fastApp.sleepMu.Unlock()
		if nJobs == 0 && !active {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	fastApp.sleepMu.Lock()
	remainingJobs := len(fastApp.sleepJobs)
	fastApp.sleepMu.Unlock()
	if remainingJobs != 0 {
		t.Fatalf("stale job leaked into sleepJobs: %d remaining", remainingJobs)
	}
	if st := fastApp.GetSleepInhibitionStatus(); st.Active {
		t.Fatalf("sleep inhibitor leaked after all jobs completed: %+v", st)
	}
	if fastAcq.Load() != fastRel.Load() {
		t.Fatalf("sleep inhibitor leak detected: acquired=%d released=%d", fastAcq.Load(), fastRel.Load())
	}
}

func TestQueueStatusPauseResumeEventsAndRetryFailedJobs(t *testing.T) {
	// 1. Pre-startup / nil-manager safety.
	unstarted := NewApp()
	if st := unstarted.GetQueueStatus(); st.Started || st.Paused {
		t.Fatalf("unstarted GetQueueStatus() = %+v, want {false false}", st)
	}
	if err := unstarted.PauseQueue(); err == nil {
		t.Fatal("expected PauseQueue error when manager is nil")
	}
	if _, err := unstarted.RetryFailedJobs(); err == nil {
		t.Fatal("expected RetryFailedJobs error when manager is nil")
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX script helper")
	}
	dir := t.TempDir()
	gateFile := filepath.Join(dir, "gate")
	firstDone := filepath.Join(dir, "first-done")
	failFile := filepath.Join(dir, "fail-mode")
	encodeScript := fmt.Sprintf(`
out=""
for arg in "$@"; do out="$arg"; done
if [ -f %q ]; then
  echo "forced encode error" >&2
  exit 1
fi
if [ ! -f %q ]; then
  touch %q
  printf "frame=1\nout_time_us=100000\nspeed=1.0x\nprogress=continue\n"
  while [ ! -f %q ]; do sleep 0.01; done
fi
printf "frame=30\nout_time_us=2000000\nspeed=2.0x\nprogress=end\n"
printf "encoded-video-bytes" > "$out"
`, failFile, firstDone, firstDone, gateFile)

	ffmpegPath, _ := writeFakeFFmpegSuite(t, filepath.Join(dir, "bin"), encodeScript)
	app := newTestApp(t, ffmpegPath)

	var eventMu sync.Mutex
	var statusEvents []QueueStatus
	app.emitEvent = func(name string, data ...any) {
		if name == queueStatusEvent && len(data) == 1 {
			if st, ok := data[0].(QueueStatus); ok {
				eventMu.Lock()
				statusEvents = append(statusEvents, st)
				eventMu.Unlock()
			}
		}
	}

	if st := app.GetQueueStatus(); st.Started || st.Paused {
		t.Fatalf("initial GetQueueStatus() = %+v, want {false false}", st)
	}

	in := filepath.Join(dir, "in.mp4")
	inData := []byte("01234567890123456789")
	if err := os.WriteFile(in, inData, 0o600); err != nil {
		t.Fatal(err)
	}
	prof := config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"}

	j1, err := app.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: filepath.Join(dir, "out1.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	j2, err := app.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: filepath.Join(dir, "out2.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if j1.InputSizeBytes != int64(len(inData)) {
		t.Fatalf("AddJob InputSizeBytes = %d, want %d", j1.InputSizeBytes, len(inData))
	}

	if err := app.StartQueue(); err != nil {
		t.Fatalf("StartQueue failed: %v", err)
	}
	if st := app.GetQueueStatus(); !st.Started || st.Paused {
		t.Fatalf("GetQueueStatus after StartQueue = %+v, want {true false}", st)
	}
	waitForAppJobState(t, app, j1.ID, model.JobRunning)

	// Pause queue: j1 finishes cleanly, j2 stays queued.
	if err := app.PauseQueue(); err != nil {
		t.Fatalf("PauseQueue failed: %v", err)
	}
	if st := app.GetQueueStatus(); !st.Started || !st.Paused {
		t.Fatalf("GetQueueStatus after PauseQueue = %+v, want {true true}", st)
	}
	if err := os.WriteFile(gateFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	j1Done := waitForAppJobState(t, app, j1.ID, model.JobCompleted)
	if j1Done.InputSizeBytes != int64(len(inData)) || j1Done.OutputSizeBytes != int64(len("encoded-video-bytes")) || j1Done.ElapsedMs < 1 {
		t.Fatalf("completed j1 metrics unexpected: %+v", j1Done)
	}

	time.Sleep(120 * time.Millisecond)
	for _, j := range app.GetJobs() {
		if j.ID == j2.ID && j.State != model.JobQueued {
			t.Fatalf("j2 should remain queued while paused, got %q", j.State)
		}
	}

	// Resume queue via StartQueue: j2 runs and completes.
	if err := app.StartQueue(); err != nil {
		t.Fatalf("resume StartQueue failed: %v", err)
	}
	waitForAppJobState(t, app, j2.ID, model.JobCompleted)

	// Verify exact sequence of queue:status events emitted.
	eventMu.Lock()
	gotEvents := append([]QueueStatus(nil), statusEvents...)
	eventMu.Unlock()
	wantEvents := []QueueStatus{
		{Started: true, Paused: false},
		{Started: true, Paused: true},
		{Started: true, Paused: false},
	}
	if len(gotEvents) != len(wantEvents) {
		t.Fatalf("queue:status events = %+v, want %+v", gotEvents, wantEvents)
	}
	for i := range wantEvents {
		if gotEvents[i] != wantEvents[i] {
			t.Fatalf("queue:status event[%d] = %+v, want %+v", i, gotEvents[i], wantEvents[i])
		}
	}

	// RetryFailedJobs via App: fail 2 jobs, cancel 1 job, then batch-retry only the 2 failed jobs.
	if err := os.WriteFile(failFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	jf1, err := app.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: filepath.Join(dir, "f1.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	jf2, err := app.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: filepath.Join(dir, "f2.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	waitForAppJobState(t, app, jf1.ID, model.JobFailed)
	waitForAppJobState(t, app, jf2.ID, model.JobFailed)

	if err := app.PauseQueue(); err != nil {
		t.Fatal(err)
	}
	jCancel, err := app.AddJob(model.JobSpec{Inputs: []string{in}, OutputPath: filepath.Join(dir, "c1.mp4"), Profile: prof})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.CancelJob(jCancel.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(failFile); err != nil {
		t.Fatal(err)
	}
	if err := app.StartQueue(); err != nil {
		t.Fatal(err)
	}

	retried, err := app.RetryFailedJobs()
	if err != nil {
		t.Fatalf("App.RetryFailedJobs failed: %v", err)
	}
	if retried != 2 {
		t.Fatalf("App.RetryFailedJobs() = %d, want 2", retried)
	}
	waitForAppJobState(t, app, jf1.ID, model.JobCompleted)
	waitForAppJobState(t, app, jf2.ID, model.JobCompleted)
	for _, j := range app.GetJobs() {
		if j.ID == jCancel.ID && j.State != model.JobCancelled {
			t.Fatalf("cancelled job %s changed state to %q after RetryFailedJobs", j.ID, j.State)
		}
	}
}

func TestExportedAppMethodsMatchWailsBindings(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("frontend", "wailsjs", "go", "main", "App.d.ts"))
	if err != nil {
		t.Fatalf("read App.d.ts: %v", err)
	}
	re := regexp.MustCompile(`(?m)^export function ([A-Za-z0-9_]+)\(`)
	matches := re.FindAllStringSubmatch(string(raw), -1)
	want := make([]string, 0, len(matches))
	for _, m := range matches {
		want = append(want, m[1])
	}
	sort.Strings(want)

	appType := reflect.TypeOf(&App{})
	got := make([]string, 0, appType.NumMethod())
	for i := range appType.NumMethod() {
		got = append(got, appType.Method(i).Name)
	}
	sort.Strings(got)

	if len(got) != 29 || !reflect.DeepEqual(got, want) {
		t.Fatalf("exported App methods mismatch Wails bindings:\n got (%d): %v\nwant (%d): %v", len(got), got, len(want), want)
	}
}
