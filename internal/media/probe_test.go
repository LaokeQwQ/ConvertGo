package media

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
)

func TestProbeRejectsRemoteAndNonRegularInputs(t *testing.T) {
	for _, input := range []string{
		"https://example.test/video.mp4",
		"rtmp://example.test/live",
		"file:///etc/passwd",
		"http:foo.mp4",
		"pipe:0",
		"concat:a.mp4|b.mp4",
		"subfile:foo",
		"data:text/plain,hi",
		"fd:3",
		"crypto:foo",
		"rtsp:127.0.0.1/live",
		"udp:127.0.0.1:5000",
		"tcp:127.0.0.1:5000",
	} {
		if _, err := Probe(context.Background(), "ffprobe", input); err == nil || !strings.Contains(err.Error(), "local") {
			t.Errorf("Probe(%q) error = %v, want local-only rejection", input, err)
		}
	}
	dir := t.TempDir()
	if _, err := Probe(context.Background(), "ffprobe", dir); err == nil {
		t.Fatal("directory accepted as media input")
	}
}

func TestValidateLocalPathAllowsColonsAndWindowsDrives(t *testing.T) {
	for _, input := range []string{
		"clip:1.mp4",
		"2026-01-01_12:30:00.mkv",
		"/tmp/dir/clip:1.mp4",
		"sub/clip:2.mp4",
		`C:\Users\demo\video.mp4`,
		"D:/clips/movie.mkv",
	} {
		if err := ValidateLocalPath(input); err != nil {
			t.Errorf("ValidateLocalPath(%q) = %v, want nil", input, err)
		}
	}
}

func TestParseProbeOutputPreservesSupportedStreamMetadata(t *testing.T) {
	data := []byte(`{"format":{"format_name":"mov,mp4","duration":"12.5"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"r_frame_rate":"30000/1001","tags":{"language":"und"}},{"index":1,"codec_type":"audio","codec_name":"aac","sample_rate":"48000","channels":2,"tags":{"language":"en"}},{"index":2,"codec_type":"subtitle","codec_name":"mov_text"},{"index":3,"codec_type":"attachment","codec_name":"ttf"}]}`)
	info, err := parseProbeOutput(data)
	if err != nil {
		t.Fatal(err)
	}
	if info.Container != "mov,mp4" || info.DurationSeconds != 12.5 || len(info.Streams) != 3 {
		t.Fatalf("parsed probe info = %+v", info)
	}
	if got := info.Streams[0]; got.Type != "video" || got.Width != 1920 || got.FrameRate != "30000/1001" {
		t.Fatalf("video stream = %+v", got)
	}
	if got := info.Streams[1]; got.Type != "audio" || got.SampleRate != "48000" || got.Language != "en" {
		t.Fatalf("audio stream = %+v", got)
	}
}

func TestParseProbeOutputHandlesNAAndNegativeDurationsAndAttachedPic(t *testing.T) {
	for _, dur := range []string{"", "N/A", "n/a", "-0.25", "-10"} {
		raw := fmt.Sprintf(`{"format":{"format_name":"mp3","duration":%q},"streams":[{"index":0,"codec_type":"audio","codec_name":"mp3","sample_rate":"44100","channels":2},{"index":1,"codec_type":"video","codec_name":"png","width":500,"height":500,"disposition":{"attached_pic":1}}]}`, dur)
		info, err := parseProbeOutput([]byte(raw))
		if err != nil {
			t.Fatalf("duration %q failed: %v", dur, err)
		}
		if info.DurationSeconds != 0 {
			t.Errorf("duration %q = %v, want 0", dur, info.DurationSeconds)
		}
		if len(info.Streams) != 2 {
			t.Fatalf("streams = %+v, want 2", info.Streams)
		}
		if info.Streams[1].Type != "attached_pic" {
			t.Errorf("attached_pic stream classified as %q, want attached_pic", info.Streams[1].Type)
		}
	}
}

func TestProbeDoesNotInvokeFFprobeForMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.mp4")
	if _, err := Probe(context.Background(), "ffprobe", path); err == nil {
		t.Fatal("missing input accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing input unexpectedly created: %v", err)
	}
}

func TestParseProbeOutputRejectsMalformedDuration(t *testing.T) {
	for _, dur := range []string{"bad", "NaN", "Inf", "+Inf"} {
		_, err := parseProbeOutput([]byte(fmt.Sprintf(`{"format":{"duration":%q}}`, dur)))
		if err == nil {
			t.Errorf("invalid duration %q accepted", dur)
		}
	}
}

func TestProbeResolvesAbsPathSurfacesStderrAndCachesByStat(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("helper uses POSIX script")
	}
	dir := t.TempDir()
	counter := filepath.Join(dir, "count")
	fakeProbe := filepath.Join(dir, "fake-ffprobe")
	script := `#!/bin/sh
last=""
for arg do last=$arg; done
case "$last" in
  -*)
    echo "FLAG_INJECTION_DETECTED: $last" >&2
    exit 2
    ;;
esac
n=$(cat '` + counter + `' 2>/dev/null || echo 0)
n=$((n+1))
echo "$n" > '` + counter + `'
printf '{"format":{"format_name":"mp4","duration":"2.5"},"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":320,"height":180}]}'
`
	if err := os.WriteFile(fakeProbe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	// Create a file starting with '-' and probe it via relative path.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	dashFile := "-leading-dash.mp4"
	if err := os.WriteFile(dashFile, []byte("v1"), 0600); err != nil {
		t.Fatal(err)
	}

	info1, err := Probe(context.Background(), fakeProbe, dashFile)
	if err != nil {
		t.Fatalf("Probe relative dash file failed: %v", err)
	}
	if !filepath.IsAbs(info1.Path) {
		t.Fatalf("returned Path not absolute: %q", info1.Path)
	}
	// Second probe with identical file stat should hit cache.
	info2, err := Probe(context.Background(), fakeProbe, dashFile)
	if err != nil {
		t.Fatalf("cached Probe failed: %v", err)
	}
	if info2.DurationSeconds != 2.5 {
		t.Fatalf("cached duration = %v", info2.DurationSeconds)
	}
	data, _ := os.ReadFile(counter)
	if strings.TrimSpace(string(data)) != "1" {
		t.Fatalf("expected 1 ffprobe invocation due to cache, got %q", strings.TrimSpace(string(data)))
	}

	// Mutating file size invalidates cache.
	if err := os.WriteFile(dashFile, []byte("v2-longer-content"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), fakeProbe, dashFile); err != nil {
		t.Fatalf("Probe after file change failed: %v", err)
	}
	data, _ = os.ReadFile(counter)
	if strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("expected cache invalidation after file change (count 2), got %q", strings.TrimSpace(string(data)))
	}

	// Failing ffprobe must surface stderr detail.
	failProbe := filepath.Join(dir, "fail-ffprobe")
	if err := os.WriteFile(failProbe, []byte("#!/bin/sh\necho 'corrupt moov atom' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), failProbe, dashFile); err == nil || !strings.Contains(err.Error(), "corrupt moov atom") {
		t.Fatalf("expected stderr in error, got %v", err)
	}
}

func TestProbeCapsConcurrency(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("helper uses POSIX script")
	}
	dir := t.TempDir()
	activeFile := filepath.Join(dir, "active")
	maxFile := filepath.Join(dir, "max")
	lockDir := filepath.Join(dir, "lock")
	fakeProbe := filepath.Join(dir, "slow-ffprobe")
	script := "#!/bin/sh\n" +
		"while ! mkdir '" + lockDir + "' 2>/dev/null; do sleep 0.005; done\n" +
		"a=$(cat '" + activeFile + "' 2>/dev/null || echo 0)\n" +
		"a=$((a+1))\necho $a > '" + activeFile + "'\n" +
		"m=$(cat '" + maxFile + "' 2>/dev/null || echo 0)\n" +
		"if [ $a -gt $m ]; then echo $a > '" + maxFile + "'; fi\n" +
		"rmdir '" + lockDir + "'\n" +
		"sleep 0.08\n" +
		"while ! mkdir '" + lockDir + "' 2>/dev/null; do sleep 0.005; done\n" +
		"a=$(cat '" + activeFile + "')\necho $((a-1)) > '" + activeFile + "'\n" +
		"rmdir '" + lockDir + "'\n" +
		"printf '{\"format\":{\"format_name\":\"mp4\",\"duration\":\"1\"},\"streams\":[{\"index\":0,\"codec_type\":\"video\",\"codec_name\":\"h264\",\"width\":64,\"height\":64}]}'\n"
	if err := os.WriteFile(fakeProbe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var failed atomic.Int32
	for i := 0; i < 8; i++ {
		path := filepath.Join(dir, fmt.Sprintf("f-%d.mp4", i))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("data-%d", i)), 0600); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			if _, err := Probe(context.Background(), fakeProbe, p); err != nil {
				failed.Add(1)
			}
		}(path)
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Fatalf("%d concurrent probes failed", failed.Load())
	}
	rawMax, err := os.ReadFile(maxFile)
	if err != nil {
		t.Fatal(err)
	}
	var observedMax int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(rawMax)), "%d", &observedMax); err != nil {
		t.Fatal(err)
	}
	if observedMax > maxConcurrentProbes {
		t.Fatalf("max concurrent ffprobe processes = %d, want <= %d", observedMax, maxConcurrentProbes)
	}
}

func TestProbeRealFFprobeMP3CoverArtAndColonFilename(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available")
	}
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "cover.png")
	mp3Path := filepath.Join(dir, "clip:1.mp3")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, ffmpegPath, "-y", "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=64x64", "-frames:v", "1", pngPath).CombinedOutput(); err != nil {
		t.Fatalf("create cover png: %v: %s", err, out)
	}
	if out, err := exec.CommandContext(ctx, ffmpegPath, "-y", "-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-i", pngPath,
		"-map", "0:a", "-map", "1:v",
		"-c:a", "libmp3lame", "-c:v", "png", "-disposition:v:0", "attached_pic",
		mp3Path,
	).CombinedOutput(); err != nil {
		t.Fatalf("create mp3 with cover art: %v: %s", err, out)
	}

	info, err := Probe(ctx, ffprobePath, mp3Path)
	if err != nil {
		t.Fatalf("Probe real mp3 with colon & cover art failed: %v", err)
	}
	hasAudio, hasVideo, hasAttachedPic := false, false, false
	for _, s := range info.Streams {
		switch s.Type {
		case "audio":
			hasAudio = true
		case "video":
			hasVideo = true
		case "attached_pic":
			hasAttachedPic = true
		}
	}
	if !hasAudio || hasVideo || !hasAttachedPic {
		t.Fatalf("unexpected streams for mp3 with cover art: audio=%v video=%v attached_pic=%v streams=%+v", hasAudio, hasVideo, hasAttachedPic, info.Streams)
	}
}
