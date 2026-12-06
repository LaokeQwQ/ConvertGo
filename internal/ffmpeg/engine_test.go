package ffmpeg

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ConvertGo/internal/config"
	"ConvertGo/internal/media"
	"ConvertGo/internal/model"
)

func argsSpec() model.JobSpec {
	return model.JobSpec{Mode: model.JobModeIndividual, Inputs: []string{"/tmp/source file;$(not-a-command).mp4"}, OutputPath: "/tmp/output file.mp4", Profile: config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"}}
}

func TestBuildArgsKeepsPathsAsSingleArguments(t *testing.T) {
	spec := argsSpec()
	spec.Crop = &model.CropRect{X: 0, Y: 0, Width: 320, Height: 180}
	spec.Width, spec.Height, spec.FrameRate = 640, 360, "30000/1001"
	spec.Profile.VideoOptions = map[string]string{"crf": "20"}
	spec.Profile.AudioOptions = map[string]string{"b:a": "128k"}
	spec.EncoderOptions = map[string]string{"preset": "fast"}
	args, err := BuildArgs(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPair(args, "-i", spec.Inputs[0]) || args[len(args)-1] != spec.OutputPath {
		t.Fatalf("paths were not preserved as argv values: %#v", args)
	}
	if strings.Contains(strings.Join(args, " "), "$(not-a-command)") == false {
		t.Fatalf("input path missing from argv: %#v", args)
	}
	if !containsPair(args, "-vf", "crop=320:180:0:0,scale=640:360,fps=30000/1001") {
		t.Fatalf("video filters missing from argv: %#v", args)
	}
	if !containsPair(args, "-crf:v", "20") || !containsPair(args, "-b:a", "128k") || !containsPair(args, "-preset", "fast") {
		t.Fatalf("encoder options received incorrect stream specifiers: %#v", args)
	}
}

func TestBuildArgsRejectsURLAndUsesSelectedStreams(t *testing.T) {
	spec := argsSpec()
	spec.Inputs[0] = "https://example.test/movie.mp4"
	if _, err := BuildArgs(spec); err == nil {
		t.Fatal("URL input accepted")
	}
	spec = argsSpec()
	video, audio := 2, 3
	spec.VideoStream, spec.AudioStreams = &video, []int{audio}
	args, err := BuildArgs(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPair(args, "-map", "0:2") || !containsPair(args, "-map", "0:3") {
		t.Fatalf("selected stream maps missing: %#v", args)
	}
}

func TestBuildArgsBuildsConcatFilter(t *testing.T) {
	spec := argsSpec()
	spec.Mode = model.JobModeConcatenate
	spec.Inputs = []string{"first.mp4", "second.mp4"}
	spec.AudioStreams = []int{1}
	args, err := BuildArgs(spec)
	if err != nil {
		t.Fatal(err)
	}
	graph := pairValue(args, "-filter_complex")
	if !strings.Contains(graph, "concat=n=2:v=1:a=1") || !containsPair(args, "-map", "[vout]") || !containsPair(args, "-map", "[aout0]") {
		t.Fatalf("invalid concat graph/outputs: %q %#v", graph, args)
	}
}

func TestBuildArgsRejectsConcatSubtitleCopyAndBurn(t *testing.T) {
	for _, mode := range []model.SubtitleMode{model.SubtitleModeCopy, model.SubtitleModeBurn} {
		spec := argsSpec()
		spec.Mode = model.JobModeConcatenate
		spec.Inputs = []string{"first.mp4", "second.mp4"}
		spec.SubtitleMode = mode
		subtitle := 2
		spec.SubtitleStream = &subtitle
		if _, err := BuildArgs(spec); err == nil || !strings.Contains(err.Error(), "unavailable in concatenate mode") {
			t.Errorf("mode %q error = %v, want explicit unsupported-mode error", mode, err)
		}
	}
}
func TestConsumeProgressParsesFramesTimeAndSpeed(t *testing.T) {
	var got []model.Progress
	data := "frame=27\nfps=24.0\nout_time_ms=1250000\nout_time=00:00:01.250000\nspeed=1.25x\nprogress=continue\nframe=30\nout_time=01:02:03.500000\nspeed=2x\nprogress=end\n"
	if err := consumeProgress(strings.NewReader(data), func(p model.Progress) { got = append(got, p) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Frame != 27 || got[0].OutTime != 1250*time.Millisecond || got[0].Speed != 1.25 {
		t.Fatalf("first progress = %+v", got)
	}
	if got[1].OutTime != time.Hour+2*time.Minute+3500*time.Millisecond || got[1].Speed != 2 {
		t.Fatalf("long progress = %+v", got[1])
	}
}

func TestEngineRunCancelsChildProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper uses a POSIX script")
	}
	path := filepath.Join(t.TempDir(), "fake-ffmpeg")
	script := "#!/bin/sh\nprintf 'frame=1\\nout_time=00:00:01.000000\\nprogress=continue\\n'\nexec sleep 10\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	engine := NewEngine(path, "")
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx, nil, nil) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "canceled") {
			t.Fatalf("Run error = %v, want cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ffmpeg child did not exit after context cancellation")
	}
}

func TestCapabilityParsersClassifyHardwareEncoders(t *testing.T) {
	output := " V..... h264_videotoolbox H.264\n V..... libx264 H.264\n V....D libvpx-vp9 VP9\n V....D libaom-av1 AV1\n A..... aac AAC\n S..... ass ASS subtitle\n S..... mov_text Timed text\n"
	video, audio := parseEncoders(output)
	if len(video) != 4 || video[0] != "h264_videotoolbox" || video[1] != "libx264" || video[2] != "libvpx-vp9" || video[3] != "libaom-av1" {
		t.Fatalf("video encoders = %#v", video)
	}
	if len(audio) != 1 || audio[0] != "aac" {
		t.Fatalf("audio encoders = %#v (subtitle encoders must be dropped)", audio)
	}
	got := classifyCodec(video[0])
	if !got.Hardware || got.Backend != "videotoolbox" || got.Codec != "h264" {
		t.Fatalf("hardware encoder classification = %+v", got)
	}
	if got := parseMuxers(" E null Null\n E crc CRC\n E mp4 MPEG-4 Part 14\n DE matroska Matroska\n D. avi AVI demuxer only\n E srt SubRip\n"); len(got) != 2 || got[0] != "mp4" || got[1] != "matroska" {
		t.Fatalf("container parser result = %#v", got)
	}
	if !containsFilter(" ... subtitles V->V Subtitle rendering", "subtitles") {
		t.Fatal("subtitle filter was not detected")
	}
}

func TestEngineCapabilitiesDiscoversContainersEncodersAndSubtitles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX script")
	}
	script := "#!/bin/sh\ncase \"$2\" in\n-encoders) printf ' V..... libx264 H.264\\n V....D libvpx-vp9 VP9\\n A..... aac AAC\\n S..... subrip SubRip\\n' ;;\n-muxers) printf ' E null Null\\n E mp4 MPEG-4\\n E webm WebM\\n' ;;\n-decoders) printf ' V..... h264 H.264\\n' ;;\n-filters) printf ' ... subtitles V->V Subtitle overlay\\n' ;;\nesac\n"
	path := filepath.Join(t.TempDir(), "fake-ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	caps, err := NewEngine(path, "").Capabilities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(caps.Containers) != 2 || len(caps.VideoEncoders) != 2 || caps.VideoEncoders[0].Name != "libx264" || caps.VideoEncoders[1].Name != "libvpx-vp9" || len(caps.AudioEncoders) != 1 || caps.AudioEncoders[0].Name != "aac" {
		t.Fatalf("discovered capabilities = %+v", caps)
	}
	if len(caps.SubtitleBurn) == 0 || len(caps.SubtitleCopy["mp4"]) != 1 || len(caps.SubtitleCopy["webm"]) != 1 {
		t.Fatalf("subtitle capabilities = %+v", caps)
	}
	if caps.ConcatSubtitles {
		t.Fatal("concat subtitle support reported although the concat filter cannot carry subtitles")
	}
}

func TestEngineCapabilitiesCachesDeduplicatesAndDiscoversHWAccels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test helper uses POSIX script")
	}
	dir := t.TempDir()
	scanCount := filepath.Join(dir, "scans")
	hwProbeCount := filepath.Join(dir, "hwprobes")
	script := `#!/bin/sh
case "$2" in
-encoders)
  n=$(cat '` + scanCount + `' 2>/dev/null || echo 0)
  echo $((n+1)) > '` + scanCount + `'
  sleep 0.08
  printf ' V..... libx264 H.264\n V..... h264_vaapi VAAPI\n A..... aac AAC\n'
  ;;
-muxers) printf ' E mp4 MPEG-4\n' ;;
-decoders) printf ' V..... h264 H.264\n V..... hevc HEVC\n V..... h264_cuvid CUVID\n' ;;
-filters) printf ' ... subtitles V->V Subtitle\n' ;;
-hwaccels) printf 'Hardware acceleration methods:\nvideotoolbox\ncuda\n' ;;
-loglevel)
  # Hardware runtime probe
  for arg do
    case "$arg" in
      vaapi=va)
        # Ensure VAAPI probes include format=nv12,hwupload and 256x256
        case "$*" in
          *256x256*format=nv12,hwupload*) exit 0 ;;
          *) exit 1 ;;
        esac
        ;;
      videotoolbox=convertgo|cuda=convertgo)
        n=$(cat '` + hwProbeCount + `' 2>/dev/null || echo 0)
        echo $((n+1)) > '` + hwProbeCount + `'
        exit 0
        ;;
    esac
  done
  exit 1
  ;;
esac
`
	path := filepath.Join(dir, "fake-ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(path, "")

	// Two concurrent Capabilities() calls should collapse into ONE scan.
	results := make(chan Capabilities, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			c, err := engine.Capabilities(context.Background())
			if err != nil {
				errs <- err
				return
			}
			results <- c
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			t.Fatal(err)
		case c := <-results:
			if len(c.VideoEncoders) != 2 || c.VideoEncoders[1].Name != "h264_vaapi" {
				t.Fatalf("expected VAAPI encoder to pass 256x256+hwupload probe, got %+v", c.VideoEncoders)
			}
			hasVT, hasCUDA := false, false
			for _, dec := range c.HardwareDecoders {
				if dec.Backend == "videotoolbox" && dec.Codec == "h264" {
					hasVT = true
				}
				if dec.Backend == "cuda" && dec.Codec == "h264" {
					hasCUDA = true
				}
			}
			if !hasVT || !hasCUDA {
				t.Fatalf("expected videotoolbox & cuda hardware decoders, got %+v", c.HardwareDecoders)
			}
		}
	}
	// Third call hits warm cache.
	if _, err := engine.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(scanCount)
	if strings.TrimSpace(string(data)) != "1" {
		t.Fatalf("expected 1 capability scan due to cache + deduplication, got %q", strings.TrimSpace(string(data)))
	}
}

func TestBuildArgsAudioOnlyVideoOnlyStreamCopyAndOptions(t *testing.T) {
	// Audio-only profile: must emit -vn and omit video mapping, filters, and VideoOptions.
	audioSpec := argsSpec()
	audioSpec.Profile.Container = "adts"
	audioSpec.Profile.VideoEncoder = ""
	audioSpec.Profile.VideoOptions = map[string]string{"crf": "23"}
	audioSpec.Profile.AudioEncoder = "aac"
	audioSpec.Profile.AudioOptions = map[string]string{"b:a": "192k"}
	audioSpec.Width, audioSpec.Height = 640, 360
	args, err := BuildArgs(audioSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !containsFlag(args, "-vn") {
		t.Fatalf("audio-only args missing -vn: %#v", args)
	}
	if containsFlag(args, "-vf") || containsFlag(args, "-c:v") || containsFlag(args, "-crf:v") || containsFlag(args, "-hwaccel") {
		t.Fatalf("audio-only args unexpectedly contained video flags: %#v", args)
	}
	if containsPair(args, "-map", "0:v:0?") || containsPair(args, "-map", "0:V:0?") {
		t.Fatalf("audio-only args unexpectedly mapped video: %#v", args)
	}

	// Video-only profile: must emit -an and omit audio mapping and AudioOptions.
	videoSpec := argsSpec()
	videoSpec.Profile.AudioEncoder = ""
	videoSpec.Profile.AudioOptions = map[string]string{"b:a": "128k"}
	videoSpec.Width, videoSpec.Height = -2, 720
	videoSpec.Profile.VideoOptions = map[string]string{"crf": "20", "movflags": "+faststart", "pix_fmt": "yuv420p"}
	videoSpec.HardwareDecode = "backend:nvenc"
	args, err = BuildArgs(videoSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !containsFlag(args, "-an") || containsFlag(args, "-c:a") || containsFlag(args, "-b:a") {
		t.Fatalf("video-only args incorrect: %#v", args)
	}
	if !containsPair(args, "-vf", "scale=-2:720") {
		t.Fatalf("-2 scale missing: %#v", args)
	}
	if !containsPair(args, "-hwaccel", "cuda") {
		t.Fatalf("nvenc hwaccel should map to cuda: %#v", args)
	}
	if !containsPair(args, "-movflags", "+faststart") || !containsPair(args, "-pix_fmt", "yuv420p") || !containsPair(args, "-crf:v", "20") {
		t.Fatalf("unscoped/scoped options incorrect: %#v", args)
	}

	// Stream copy: -c:v copy -c:a copy, no -vf or -hwaccel.
	copySpec := argsSpec()
	copySpec.Profile.VideoEncoder = "copy"
	copySpec.Profile.AudioEncoder = "copy"
	args, err = BuildArgs(copySpec)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPair(args, "-c:v", "copy") || !containsPair(args, "-c:a", "copy") || containsFlag(args, "-vf") || containsFlag(args, "-hwaccel") {
		t.Fatalf("stream copy args incorrect: %#v", args)
	}
}

func TestBuildArgsConcatAudioOnlySilentAndSubtitleBurnOrdinal(t *testing.T) {
	// Concat audio-only profile.
	audioConcat := argsSpec()
	audioConcat.Mode = model.JobModeConcatenate
	audioConcat.Inputs = []string{"a.mp3", "b.mp3"}
	audioConcat.Profile.Container = "mp3"
	audioConcat.Profile.VideoEncoder = ""
	audioConcat.Profile.AudioEncoder = "libmp3lame"
	args, err := BuildArgs(audioConcat)
	if err != nil {
		t.Fatal(err)
	}
	graph := pairValue(args, "-filter_complex")
	if !strings.Contains(graph, "concat=n=2:v=0:a=1") || !containsFlag(args, "-vn") {
		t.Fatalf("audio-only concat args invalid: %q %#v", graph, args)
	}

	// Concat silent video-only inputs (HasAudioInput=false even with AudioEncoder set).
	silentConcat := argsSpec()
	silentConcat.Mode = model.JobModeConcatenate
	silentConcat.Inputs = []string{"v1.mp4", "v2.mp4"}
	hasVideo, hasAudio := true, false
	silentConcat.HasVideoInput, silentConcat.HasAudioInput = &hasVideo, &hasAudio
	args, err = BuildArgs(silentConcat)
	if err != nil {
		t.Fatal(err)
	}
	graph = pairValue(args, "-filter_complex")
	if !strings.Contains(graph, "concat=n=2:v=1:a=0") || !strings.Contains(graph, "setsar=1") || !containsFlag(args, "-an") {
		t.Fatalf("silent video concat args invalid: %q %#v", graph, args)
	}

	// Subtitle burn-in uses SubtitleOrdinal (not global stream index) and PTS shift for TrimStart.
	burnSpec := argsSpec()
	burnSpec.Inputs = []string{"/tmp/Director's Cut.mkv"}
	globalIdx, ord := 2, 0
	burnSpec.SubtitleStream = &globalIdx
	burnSpec.SubtitleOrdinal = &ord
	burnSpec.SubtitleMode = model.SubtitleModeBurn
	burnSpec.TrimStart = 1500 * time.Millisecond
	args, err = BuildArgs(burnSpec)
	if err != nil {
		t.Fatal(err)
	}
	vf := pairValue(args, "-vf")
	if !strings.Contains(vf, "setpts=PTS+1.5/TB,") || !strings.Contains(vf, ":si=0,setpts=PTS-STARTPTS") {
		t.Fatalf("subtitle burn-in vf missing ordinal or PTS compensation: %q", vf)
	}
}

func TestConsumeProgressGuardsNaNInfAndOverflowAndTailBuffer(t *testing.T) {
	var got []model.Progress
	data := "frame=5\nout_time_ms=99999999999999999\nspeed=infx\nprogress=continue\nframe=6\nout_time_us=2500000\nspeed=NaNx\nprogress=continue\nout_time=99999999:00:00.0\nspeed=+Infx\nprogress=end\n"
	if err := consumeProgress(strings.NewReader(data), func(p model.Progress) { got = append(got, p) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("progress count = %d, want 3", len(got))
	}
	if got[0].Speed != 0 || got[0].OutTime <= 0 {
		t.Fatalf("overflow/inf progress = %+v", got[0])
	}
	if got[1].OutTime != 2500*time.Millisecond || got[1].Speed != 0 {
		t.Fatalf("out_time_us/NaN progress = %+v", got[1])
	}
	if got[2].Speed != 0 {
		t.Fatalf("+Inf speed was not rejected: %+v", got[2])
	}

	tb := newTailBuffer(16)
	_, _ = tb.Write([]byte("0123456789"))
	_, _ = tb.Write([]byte("abcdefghij"))
	if s := tb.String(); s != "... 456789abcdefghij" {
		t.Fatalf("tailBuffer = %q, want %q", s, "... 456789abcdefghij")
	}
}

func TestRealFFmpegCapabilitiesAndConversions(t *testing.T) {
	ffmpegPath, err := lookPathFFmpeg()
	if err != nil {
		t.Skip("real ffmpeg not installed")
	}
	ffprobePath, err := lookPathFFprobe()
	if err != nil {
		t.Skip("real ffprobe not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	engine := NewEngine(ffmpegPath, ffprobePath)
	caps, err := engine.Capabilities(ctx)
	if err != nil {
		t.Fatalf("Capabilities failed: %v", err)
	}
	// Verify libvpx-vp9 discovered.
	foundVP9 := false
	for _, enc := range caps.VideoEncoders {
		if enc.Name == "libvpx-vp9" {
			foundVP9 = true
			break
		}
	}
	if !foundVP9 {
		t.Fatalf("libvpx-vp9 missing from real ffmpeg VideoEncoders")
	}
	// Verify NO subtitle encoders in AudioEncoders.
	for _, enc := range caps.AudioEncoders {
		switch enc.Name {
		case "ass", "ssa", "srt", "subrip", "mov_text", "webvtt", "dvbsub", "dvdsub", "text", "ttml":
			t.Fatalf("subtitle encoder %q polluted AudioEncoders", enc.Name)
		}
	}
	// Verify debug/pseudo muxers filtered out and common containers come first.
	for _, c := range caps.Containers {
		switch c {
		case "null", "crc", "framecrc", "md5", "framemd5", "hash", "tee", "rawvideo", "srt", "webvtt", "ass":
			t.Fatalf("non-media muxer %q leaked into Containers", c)
		}
	}
	if len(caps.Containers) < 3 || caps.Containers[0] != "mp4" || caps.Containers[1] != "matroska" {
		t.Fatalf("expected mp4, matroska first in Containers, got %v", caps.Containers[:min(5, len(caps.Containers))])
	}

	dir := t.TempDir()
	subPath := filepath.Join(dir, "sub.srt")
	if err := os.WriteFile(subPath, []byte("1\n00:00:00,000 --> 00:00:03,000\nHello ConvertGo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Create MKV with apostrophe in name: stream 0=video, 1=audio, 2=subtitle (ordinal 0).
	mkvInput := filepath.Join(dir, "Director's Cut.mkv")
	if err := engine.Run(ctx, []string{
		"-y", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-i", subPath,
		"-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", "-c:s", "srt",
		mkvInput,
	}, nil); err != nil {
		t.Fatalf("generate test mkv: %v", err)
	}

	info, err := engine.Probe(ctx, mkvInput)
	if err != nil {
		t.Fatalf("probe mkv: %v", err)
	}

	// 1. Audio-only conversion from video input to ADTS (AAC) -> must succeed with 0 video streams!
	adtsOut := filepath.Join(dir, "audio.aac")
	adtsSpec := PrepareSpecForMedia(model.JobSpec{
		Mode:       model.JobModeIndividual,
		Inputs:     []string{mkvInput},
		OutputPath: adtsOut,
		Profile:    config.Profile{ID: "audio-aac", Name: "AAC", Container: "adts", AudioEncoder: "aac", AudioOptions: map[string]string{"b:a": "128k"}},
	}, []media.MediaInfo{info})
	adtsArgs, err := BuildArgs(adtsSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Run(ctx, adtsArgs, nil); err != nil {
		t.Fatalf("audio-only ADTS conversion failed: %v", err)
	}
	adtsInfo, err := engine.Probe(ctx, adtsOut)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range adtsInfo.Streams {
		if s.Type == "video" {
			t.Fatalf("audio-only ADTS output unexpectedly contains video stream: %+v", adtsInfo.Streams)
		}
	}

	// 2. Stream copy remux MKV -> MP4!
	copyOut := filepath.Join(dir, "remux.mp4")
	copySpec := PrepareSpecForMedia(model.JobSpec{
		Mode:       model.JobModeIndividual,
		Inputs:     []string{mkvInput},
		OutputPath: copyOut,
		Profile:    config.Profile{ID: "copy", Name: "Copy", Container: "mp4", VideoEncoder: "copy", AudioEncoder: "copy", VideoOptions: map[string]string{"movflags": "+faststart"}},
	}, []media.MediaInfo{info})
	copyArgs, err := BuildArgs(copySpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Run(ctx, copyArgs, nil); err != nil {
		t.Fatalf("stream copy remux failed: %v", err)
	}

	// 3. Subtitle burn-in with global stream index 2 (ordinal 0), apostrophe filename, AND TrimStart > 0!
	burnOut := filepath.Join(dir, "burned.mp4")
	globalSubIdx := 2
	burnSpec := PrepareSpecForMedia(model.JobSpec{
		Mode:           model.JobModeIndividual,
		Inputs:         []string{mkvInput},
		OutputPath:     burnOut,
		Profile:        config.Profile{ID: "mp4", Name: "MP4", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac", VideoOptions: map[string]string{"preset": "ultrafast", "pix_fmt": "yuv420p"}},
		SubtitleStream: &globalSubIdx,
		SubtitleMode:   model.SubtitleModeBurn,
		TrimStart:      500 * time.Millisecond,
		Width:          -2,
		Height:         120,
	}, []media.MediaInfo{info})
	if burnSpec.SubtitleOrdinal == nil || *burnSpec.SubtitleOrdinal != 0 {
		t.Fatalf("expected SubtitleOrdinal=0 for global index 2, got %v", burnSpec.SubtitleOrdinal)
	}
	burnArgs, err := BuildArgs(burnSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Run(ctx, burnArgs, nil); err != nil {
		t.Fatalf("real ffmpeg subtitle burn-in with apostrophe & trim failed: %v", err)
	}

	// 4. Concat clips with different codecs (libx264 vs libvpx) and mismatched SAR (1:1 vs 4:3) -> setsar=1 normalizes!
	clip1 := filepath.Join(dir, "c1.mkv")
	clip2 := filepath.Join(dir, "c2.mkv")
	if err := engine.Run(ctx, []string{
		"-y", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "color=c=red:duration=1:size=320x180:rate=10,setsar=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", clip1,
	}, nil); err != nil {
		t.Fatalf("generate clip1: %v", err)
	}
	if err := engine.Run(ctx, []string{
		"-y", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "color=c=blue:duration=1:size=320x180:rate=10,setsar=4/3",
		"-f", "lavfi", "-i", "sine=frequency=880:duration=1",
		"-c:v", "libvpx", "-c:a", "libmp3lame", clip2,
	}, nil); err != nil {
		t.Fatalf("generate clip2: %v", err)
	}
	c1Info, err := engine.Probe(ctx, clip1)
	if err != nil {
		t.Fatal(err)
	}
	c2Info, err := engine.Probe(ctx, clip2)
	if err != nil {
		t.Fatal(err)
	}
	concatOut := filepath.Join(dir, "concat.mp4")
	concatSpec := PrepareSpecForMedia(model.JobSpec{
		Mode:       model.JobModeConcatenate,
		Inputs:     []string{clip1, clip2},
		OutputPath: concatOut,
		Profile:    config.Profile{ID: "mp4", Name: "MP4", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac", VideoOptions: map[string]string{"preset": "ultrafast"}},
	}, []media.MediaInfo{c1Info, c2Info})
	concatArgs, err := BuildArgs(concatSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Run(ctx, concatArgs, nil); err != nil {
		t.Fatalf("real ffmpeg concat with different codecs & SAR failed: %v", err)
	}

	// 5. Audio-only concat from two audio files!
	a1 := filepath.Join(dir, "a1.mp3")
	a2 := filepath.Join(dir, "a2.flac")
	if err := engine.Run(ctx, []string{"-y", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:duration=1", "-c:a", "libmp3lame", a1}, nil); err != nil {
		t.Fatal(err)
	}
	if err := engine.Run(ctx, []string{"-y", "-v", "error", "-f", "lavfi", "-i", "sine=frequency=880:duration=1", "-c:a", "flac", a2}, nil); err != nil {
		t.Fatal(err)
	}
	a1Info, err := engine.Probe(ctx, a1)
	if err != nil {
		t.Fatal(err)
	}
	a2Info, err := engine.Probe(ctx, a2)
	if err != nil {
		t.Fatal(err)
	}
	audioConcatOut := filepath.Join(dir, "joined.mp3")
	audioConcatSpec := PrepareSpecForMedia(model.JobSpec{
		Mode:       model.JobModeConcatenate,
		Inputs:     []string{a1, a2},
		OutputPath: audioConcatOut,
		Profile:    config.Profile{ID: "mp3", Name: "MP3", Container: "mp3", VideoEncoder: "", AudioEncoder: "libmp3lame"},
	}, []media.MediaInfo{a1Info, a2Info})
	audioConcatArgs, err := BuildArgs(audioConcatSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Run(ctx, audioConcatArgs, nil); err != nil {
		t.Fatalf("real ffmpeg audio-only concat failed: %v", err)
	}
}

func lookPathFFmpeg() (string, error) {
	return exec.LookPath("ffmpeg")
}

func lookPathFFprobe() (string, error) {
	return exec.LookPath("ffprobe")
}

func containsFlag(args []string, flag string) bool {
	for _, arg := range args {
		if arg == flag {
			return true
		}
	}
	return false
}

func containsPair(args []string, key, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key && args[i+1] == value {
			return true
		}
	}
	return false
}

func pairValue(args []string, key string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == key {
			return args[i+1]
		}
	}
	return ""
}
