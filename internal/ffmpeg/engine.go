package ffmpeg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ConvertGo/internal/media"
	"ConvertGo/internal/model"
	"ConvertGo/internal/platform"
)

const (
	maxStderrBytes   = 32 * 1024
	maxOutTimeMicros = math.MaxInt64 / int64(time.Microsecond)
	maxOutTimeHours  = math.MaxInt64/int64(time.Hour) - 1
)

type capCacheKey struct {
	path    string
	size    int64
	modTime int64
}

type capInFlight struct {
	done chan struct{}
	caps Capabilities
	err  error
}

type Engine struct {
	ffmpegPath  string
	ffprobePath string

	capMu       sync.Mutex
	capCached   bool
	capKey      capCacheKey
	capValue    Capabilities
	capInFlight *capInFlight
}

func NewEngine(ffmpegPath, ffprobePath string) *Engine {
	return &Engine{ffmpegPath: ffmpegPath, ffprobePath: ffprobePath}
}

func (e *Engine) FFprobePath() string {
	if e == nil {
		return ""
	}
	return e.ffprobePath
}

func (e *Engine) Probe(ctx context.Context, inputPath string) (media.MediaInfo, error) {
	if e == nil {
		return media.MediaInfo{}, errors.New("ffmpeg engine is nil")
	}
	return media.Probe(ctx, e.ffprobePath, inputPath)
}

// PrepareSpecForMedia returns a copy of spec annotated with probed stream
// availability and the 0-based subtitle ordinal needed for subtitle burn-in.
func PrepareSpecForMedia(spec model.JobSpec, infos []media.MediaInfo) model.JobSpec {
	if len(infos) == 0 {
		return spec
	}
	first := infos[0]
	hasVideo := false
	hasAudio := false
	for _, stream := range first.Streams {
		switch stream.Type {
		case "video":
			if spec.VideoStream == nil || stream.Index == *spec.VideoStream {
				hasVideo = true
			}
		case "audio":
			if len(spec.AudioStreams) == 0 {
				hasAudio = true
			} else {
				for _, idx := range spec.AudioStreams {
					if stream.Index == idx {
						hasAudio = true
						break
					}
				}
			}
		}
	}
	spec.HasVideoInput = &hasVideo
	spec.HasAudioInput = &hasAudio

	if spec.SubtitleMode == model.SubtitleModeBurn && spec.SubtitleStream != nil {
		ordinal := 0
		for _, stream := range first.Streams {
			if stream.Type != "subtitle" {
				continue
			}
			if stream.Index == *spec.SubtitleStream {
				ord := ordinal
				spec.SubtitleOrdinal = &ord
				break
			}
			ordinal++
		}
	}
	return spec
}

func BuildArgs(spec model.JobSpec) ([]string, error) {
	spec.ApplyDefaults()
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if err := media.ValidateLocalPath(spec.OutputPath); err != nil {
		return nil, fmt.Errorf("output path: %w", err)
	}
	if err := validateOutputPath(spec.OutputPath); err != nil {
		return nil, err
	}
	videoEnc := strings.TrimSpace(spec.Profile.VideoEncoder)
	audioEnc := strings.TrimSpace(spec.Profile.AudioEncoder)
	includeVideo := videoEnc != ""
	if includeVideo && spec.HasVideoInput != nil {
		includeVideo = *spec.HasVideoInput
	}
	includeAudio := audioEnc != ""
	if includeAudio && spec.HasAudioInput != nil {
		includeAudio = *spec.HasAudioInput
	}
	if !includeVideo && !includeAudio {
		return nil, errors.New("no matching video or audio streams for the selected profile")
	}

	args := []string{"-hide_banner", "-nostdin", "-progress", "pipe:1", "-nostats"}
	if includeVideo && videoEnc != "copy" {
		if strings.HasPrefix(spec.HardwareDecode, "backend:") {
			backend := strings.TrimSpace(strings.TrimPrefix(spec.HardwareDecode, "backend:"))
			if strings.EqualFold(backend, "nvenc") {
				backend = "cuda"
			}
			args = append(args, "-hwaccel", backend)
		} else if spec.HardwareDecode == "auto" {
			args = append(args, "-hwaccel", "auto")
		}
	}
	for _, input := range spec.Inputs {
		if err := media.ValidateLocalPath(input); err != nil {
			return nil, err
		}
		if spec.TrimStart > 0 {
			args = append(args, "-ss", seconds(spec.TrimStart))
		}
		if spec.TrimEnd > 0 {
			args = append(args, "-to", seconds(spec.TrimEnd))
		}
		args = append(args, "-i", input)
	}
	if spec.Mode == model.JobModeConcatenate {
		if spec.SubtitleMode != model.SubtitleModeNone {
			return nil, errors.New("subtitle copy and burn-in are unavailable in concatenate mode")
		}
		graph, outputs, err := concatFilter(spec, includeVideo, includeAudio)
		if err != nil {
			return nil, err
		}
		args = append(args, "-filter_complex", graph)
		for _, output := range outputs {
			args = append(args, "-map", output)
		}
	} else {
		appendIndividualMaps(&args, spec, includeVideo, includeAudio)
		if includeVideo && videoEnc != "copy" {
			filters, err := videoFilters(spec, spec.Inputs[0])
			if err != nil {
				return nil, err
			}
			if len(filters) != 0 {
				args = append(args, "-vf", strings.Join(filters, ","))
			}
		}
	}
	if includeVideo {
		args = appendCodecOptions(args, "v", videoEnc, spec.Profile.VideoOptions)
	} else {
		args = append(args, "-vn")
	}
	if includeAudio {
		args = appendCodecOptions(args, "a", audioEnc, spec.Profile.AudioOptions)
	} else {
		args = append(args, "-an")
	}
	args = appendEncoderOptions(args, spec.EncoderOptions)
	args = append(args, "-f", spec.Profile.Container, spec.OutputPath)
	return args, nil
}

func appendIndividualMaps(args *[]string, spec model.JobSpec, includeVideo, includeAudio bool) {
	if includeVideo {
		if spec.VideoStream == nil {
			*args = append(*args, "-map", "0:V:0?")
		} else {
			*args = append(*args, "-map", fmt.Sprintf("0:%d", *spec.VideoStream))
		}
	}
	if includeAudio {
		if len(spec.AudioStreams) == 0 {
			*args = append(*args, "-map", "0:a?")
		} else {
			for _, index := range spec.AudioStreams {
				if index < 0 {
					return
				}
				*args = append(*args, "-map", fmt.Sprintf("0:%d", index))
			}
		}
	}
	if spec.SubtitleMode == model.SubtitleModeCopy && spec.SubtitleStream != nil {
		*args = append(*args, "-map", fmt.Sprintf("0:%d", *spec.SubtitleStream), "-c:s", "copy")
	}
}

func concatFilter(spec model.JobSpec, includeVideo, includeAudio bool) (string, []string, error) {
	var audio []int
	if includeAudio {
		audio = spec.AudioStreams
		if len(audio) == 0 {
			audio = []int{-1}
		}
	}
	if !includeVideo && len(audio) == 0 {
		return "", nil, errors.New("concatenate requires at least one selected stream")
	}
	filters := make([]string, 0, len(spec.Inputs)*(len(audio)+1)+1)
	concatInputs := make([]string, 0, len(spec.Inputs)*(len(audio)+1))
	outputs := make([]string, 0, len(audio)+1)
	for i := range spec.Inputs {
		if includeVideo {
			stream := "V:0"
			if spec.VideoStream != nil {
				stream = strconv.Itoa(*spec.VideoStream)
			}
			chain, err := videoFilters(spec, spec.Inputs[i])
			if err != nil {
				return "", nil, err
			}
			// Normalize sample aspect ratio so clips with mismatched SAR concat cleanly.
			chain = append(chain, "setsar=1")
			prefix := fmt.Sprintf("[%d:%s]", i, stream)
			label := fmt.Sprintf("v%d", i)
			filters = append(filters, prefix+strings.Join(chain, ",")+"["+label+"]")
			concatInputs = append(concatInputs, "["+label+"]")
		}
		for j, stream := range audio {
			selector := "a:0"
			if stream >= 0 {
				selector = strconv.Itoa(stream)
			}
			label := fmt.Sprintf("a%d_%d", i, j)
			filters = append(filters, fmt.Sprintf("[%d:%s]anull[%s]", i, selector, label))
			concatInputs = append(concatInputs, "["+label+"]")
		}
	}
	if len(concatInputs) == 0 {
		return "", nil, errors.New("concatenate requires at least one selected stream")
	}
	outLabels := make([]string, 0, len(audio)+1)
	if includeVideo {
		outLabels = append(outLabels, "vout")
		outputs = append(outputs, "[vout]")
	}
	for j := range audio {
		label := fmt.Sprintf("aout%d", j)
		outLabels = append(outLabels, label)
		outputs = append(outputs, "["+label+"]")
	}
	filters = append(filters, strings.Join(concatInputs, "")+fmt.Sprintf("concat=n=%d:v=%d:a=%d", len(spec.Inputs), boolInt(includeVideo), len(audio))+"["+strings.Join(outLabels, "][")+"]")
	return strings.Join(filters, ";"), outputs, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func videoFilters(spec model.JobSpec, input string) ([]string, error) {
	filters := make([]string, 0, 7)
	if spec.Deinterlace {
		filters = append(filters, "yadif")
	}
	if spec.Crop != nil {
		filters = append(filters, fmt.Sprintf("crop=%d:%d:%d:%d", spec.Crop.Width, spec.Crop.Height, spec.Crop.X, spec.Crop.Y))
	}
	if spec.Width != 0 || spec.Height != 0 {
		filters = append(filters, fmt.Sprintf("scale=%d:%d", spec.Width, spec.Height))
	}
	if spec.FrameRate != "" {
		filters = append(filters, "fps="+spec.FrameRate)
	}
	if spec.SubtitleMode == model.SubtitleModeBurn && spec.SubtitleStream != nil {
		si := *spec.SubtitleStream
		if spec.SubtitleOrdinal != nil {
			si = *spec.SubtitleOrdinal
		}
		subFilter := fmt.Sprintf("subtitles=filename=%s:si=%d", escapeFilterPath(input), si)
		if spec.TrimStart > 0 {
			filters = append(
				filters,
				fmt.Sprintf("setpts=PTS+%s/TB", seconds(spec.TrimStart)),
				subFilter,
				"setpts=PTS-STARTPTS",
			)
		} else {
			filters = append(filters, subFilter)
		}
	}
	return filters, nil
}

// escapeFilterPath applies FFmpeg's two-level unquoted filtergraph escaping so
// filenames containing apostrophes, colons, backslashes, brackets, commas,
// semicolons, equals signs, or leading/trailing spaces pass through avfilter
// intact on Unix and Windows.
func escapeFilterPath(path string) string {
	var lvl1 strings.Builder
	lvl1.Grow(len(path) + 8)
	for _, r := range path {
		if strings.ContainsRune("\\:'= \t\r\n", r) {
			lvl1.WriteByte('\\')
		}
		lvl1.WriteRune(r)
	}
	var lvl2 strings.Builder
	s1 := lvl1.String()
	lvl2.Grow(len(s1) + 8)
	for _, r := range s1 {
		if strings.ContainsRune("\\'[],; \t\r\n", r) {
			lvl2.WriteByte('\\')
		}
		lvl2.WriteRune(r)
	}
	return lvl2.String()
}

func appendCodecOptions(args []string, stream, encoder string, options map[string]string) []string {
	if encoder == "" {
		return args
	}
	args = append(args, "-c:"+stream, encoder)
	return appendEncoderOptionsForStream(args, stream, options)
}

func appendEncoderOptions(args []string, options map[string]string) []string {
	return appendEncoderOptionsForStream(args, "", options)
}

func appendEncoderOptionsForStream(args []string, stream string, options map[string]string) []string {
	originalKeys := make([]string, 0, len(options))
	for key := range options {
		originalKeys = append(originalKeys, key)
	}
	sort.Strings(originalKeys)
	for _, original := range originalKeys {
		key := strings.TrimLeft(strings.TrimSpace(original), "-")
		if key == "" {
			continue
		}
		flag := "-" + key
		if stream != "" && !strings.Contains(key, ":") && !isUnscopedFFmpegOption(key) {
			flag += ":" + stream
		}
		args = append(args, flag, options[original])
	}
	return args
}

func isUnscopedFFmpegOption(key string) bool {
	switch strings.ToLower(key) {
	case "movflags", "pix_fmt", "sample_fmt", "f", "faststart",
		"ar", "ac", "channel_layout", "ch_layout",
		"fflags", "max_muxing_queue_size", "avoid_negative_ts",
		"shortest", "threads", "vsync", "fps_mode",
		"id3v2_version", "write_id3v1", "write_xing", "brand",
		"reserve_index_space", "cluster_size_limit", "cluster_time_limit",
		"x264-params", "x265-params", "svtav1-params", "aom-params":
		return true
	}
	return false
}

func seconds(duration time.Duration) string {
	return strconv.FormatFloat(duration.Seconds(), 'f', -1, 64)
}

func (e *Engine) Run(ctx context.Context, args []string, emit func(model.Progress)) error {
	if e == nil || strings.TrimSpace(e.ffmpegPath) == "" {
		return errors.New("ffmpeg executable path is required")
	}
	if ctx == nil {
		return errors.New("context is required")
	}
	cmd := exec.CommandContext(ctx, e.ffmpegPath, args...)
	platform.ConfigureCmd(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("open ffmpeg progress stream: %w", err)
	}
	stderr := newTailBuffer(maxStderrBytes)
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	progressErr := consumeProgress(stdout, emit)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if progressErr != nil {
		return fmt.Errorf("read ffmpeg progress: %w", progressErr)
	}
	if waitErr != nil {
		if detail := stderr.String(); detail != "" {
			return fmt.Errorf("ffmpeg failed: %w: %s", waitErr, detail)
		}
		return fmt.Errorf("ffmpeg failed: %w", waitErr)
	}
	return nil
}

func consumeProgress(r io.Reader, emit func(model.Progress)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	current := model.Progress{}
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), "=")
		if !ok {
			continue
		}
		switch key {
		case "frame":
			current.Frame, _ = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		case "out_time_us", "out_time_ms":
			if micros, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64); err == nil && micros >= 0 {
				if micros > maxOutTimeMicros {
					micros = maxOutTimeMicros
				}
				current.OutTime = time.Duration(micros) * time.Microsecond
			}
		case "out_time":
			if duration, err := parseFFmpegTime(strings.TrimSpace(value)); err == nil {
				current.OutTime = duration
			}
		case "speed":
			if speed, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(value), "x"), 64); err == nil && speed >= 0 && !math.IsNaN(speed) && !math.IsInf(speed, 0) {
				current.Speed = speed
			}
		case "progress":
			if emit != nil {
				emit(current)
			}
			current = model.Progress{}
		}
	}
	return scanner.Err()
}

func parseFFmpegTime(value string) (time.Duration, error) {
	parts := strings.Split(value, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("invalid time %q", value)
	}
	hours, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || hours < 0 || hours > maxOutTimeHours {
		return 0, fmt.Errorf("invalid time %q", value)
	}
	minutes, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || minutes < 0 || minutes >= 60 {
		return 0, fmt.Errorf("invalid time %q", value)
	}
	secs, err := strconv.ParseFloat(parts[2], 64)
	if err != nil || secs < 0 || secs >= 60 || math.IsInf(secs, 0) || math.IsNaN(secs) {
		return 0, fmt.Errorf("invalid time %q", value)
	}
	return time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute + time.Duration(secs*float64(time.Second)), nil
}

func validateOutputPath(path string) error {
	if strings.TrimSpace(path) == "" || strings.IndexByte(path, 0) >= 0 {
		return errors.New("output path is required")
	}
	if filepath.Clean(path) == "." {
		return errors.New("output path must name a file")
	}
	return nil
}

type tailBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func newTailBuffer(max int) *tailBuffer {
	return &tailBuffer{max: max}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if t.max <= 0 {
		return n, nil
	}
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		t.truncated = true
		return n, nil
	}
	if len(t.buf)+len(p) > t.max {
		drop := len(t.buf) + len(p) - t.max
		copy(t.buf, t.buf[drop:])
		t.buf = t.buf[:len(t.buf)-drop]
		t.truncated = true
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

func (t *tailBuffer) String() string {
	s := strings.TrimSpace(string(t.buf))
	if t.truncated && s != "" {
		return "... " + s
	}
	return s
}
