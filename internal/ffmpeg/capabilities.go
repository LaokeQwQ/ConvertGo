package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"ConvertGo/internal/platform"
)

const (
	capabilityQueryTimeout = 10 * time.Second
	maxHardwareProbes      = 4
)

type CodecCapability struct {
	Name     string `json:"name"`
	Codec    string `json:"codec"`
	Hardware bool   `json:"hardware"`
	Backend  string `json:"backend"`
}

type Capabilities struct {
	Containers       []string            `json:"containers"`
	VideoEncoders    []CodecCapability   `json:"videoEncoders"`
	AudioEncoders    []CodecCapability   `json:"audioEncoders"`
	HardwareDecoders []CodecCapability   `json:"hardwareDecoders"`
	SubtitleCopy     map[string][]string `json:"subtitleCopy"`
	SubtitleBurn     []string            `json:"subtitleBurn"`
	ConcatSubtitles  bool                `json:"concatSubtitles"`
}

var codecName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// priorityContainers defines common media file containers shown first in UI dropdowns.
var priorityContainers = []string{
	"mp4", "matroska", "webm", "mov",
	"mp3", "adts", "flac", "ogg", "opus", "wav", "ipod",
	"mpegts", "avi", "flv", "gif", "webp",
}

// allowedMediaMuxers enumerates real single-file media muxers, excluding debug,
// hash, pseudo, subtitle-only, streaming-segment, raw-frame, and output-device muxers.
var allowedMediaMuxers = map[string]struct{}{
	"3g2": {}, "3gp": {}, "ac3": {}, "adts": {}, "aiff": {}, "alaw": {},
	"amr": {}, "apng": {}, "asf": {}, "avi": {}, "avif": {}, "caf": {},
	"dts": {}, "dv": {}, "dvd": {}, "eac3": {}, "f4v": {}, "flac": {},
	"flv": {}, "gif": {}, "ipod": {}, "ivf": {}, "m4v": {}, "matroska": {},
	"mov": {}, "mp2": {}, "mp3": {}, "mp4": {}, "mpeg": {}, "mpegts": {},
	"mulaw": {}, "mxf": {}, "nut": {}, "oga": {}, "ogg": {}, "ogv": {},
	"opus": {}, "rm": {}, "spx": {}, "svcd": {}, "truehd": {}, "tta": {},
	"vcd": {}, "vob": {}, "w64": {}, "wav": {}, "webm": {}, "webp": {},
	"wtv": {}, "wv": {},
}

var recognizedHWAccelBackends = map[string]struct{}{
	"videotoolbox": {}, "cuda": {}, "vaapi": {}, "qsv": {},
	"d3d11va": {}, "dxva2": {}, "amf": {}, "vdpau": {},
}

var hwAccelVideoCodecs = []string{
	"h264", "hevc", "vp9", "av1", "mpeg2video", "vp8", "prores",
}

func (e *Engine) Capabilities(ctx context.Context) (Capabilities, error) {
	if e == nil || strings.TrimSpace(e.ffmpegPath) == "" {
		return Capabilities{}, errors.New("ffmpeg executable path is required")
	}
	if ctx == nil {
		return Capabilities{}, errors.New("context is required")
	}
	key := e.capabilityCacheKey()

	for {
		e.capMu.Lock()
		if e.capCached && e.capKey == key {
			cached := cloneCapabilities(e.capValue)
			e.capMu.Unlock()
			return cached, nil
		}
		if inflight := e.capInFlight; inflight != nil {
			e.capMu.Unlock()
			select {
			case <-inflight.done:
				if inflight.err != nil {
					// If the leader failed only because its own context was cancelled
					// while our context is still active, retry as a fresh leader.
					if ctx.Err() == nil && errors.Is(inflight.err, context.Canceled) {
						continue
					}
					return Capabilities{}, inflight.err
				}
				return cloneCapabilities(inflight.caps), nil
			case <-ctx.Done():
				return Capabilities{}, ctx.Err()
			}
		}
		inflight := &capInFlight{done: make(chan struct{})}
		e.capInFlight = inflight
		e.capMu.Unlock()

		caps, err := e.scanCapabilities(ctx)

		e.capMu.Lock()
		inflight.caps = caps
		inflight.err = err
		if err == nil {
			e.capCached = true
			e.capKey = key
			e.capValue = cloneCapabilities(caps)
		}
		e.capInFlight = nil
		close(inflight.done)
		e.capMu.Unlock()

		if err != nil {
			return Capabilities{}, err
		}
		return cloneCapabilities(caps), nil
	}
}

func (e *Engine) capabilityCacheKey() capCacheKey {
	key := capCacheKey{path: e.ffmpegPath}
	if info, err := os.Stat(e.ffmpegPath); err == nil {
		key.size = info.Size()
		key.modTime = info.ModTime().UnixNano()
		return key
	}
	if resolved, err := exec.LookPath(e.ffmpegPath); err == nil {
		key.path = resolved
		if info, err := os.Stat(resolved); err == nil {
			key.size = info.Size()
			key.modTime = info.ModTime().UnixNano()
		}
	}
	return key
}

func cloneCapabilities(src Capabilities) Capabilities {
	out := Capabilities{
		Containers:       append([]string{}, src.Containers...),
		VideoEncoders:    append([]CodecCapability{}, src.VideoEncoders...),
		AudioEncoders:    append([]CodecCapability{}, src.AudioEncoders...),
		HardwareDecoders: append([]CodecCapability{}, src.HardwareDecoders...),
		SubtitleCopy:     make(map[string][]string, len(src.SubtitleCopy)),
		SubtitleBurn:     append([]string{}, src.SubtitleBurn...),
		ConcatSubtitles:  src.ConcatSubtitles,
	}
	for k, v := range src.SubtitleCopy {
		out.SubtitleCopy[k] = append([]string{}, v...)
	}
	return out
}

func (e *Engine) scanCapabilities(ctx context.Context) (Capabilities, error) {
	encoders, err := e.query(ctx, "-encoders")
	if err != nil {
		return Capabilities{}, err
	}
	muxers, err := e.query(ctx, "-muxers")
	if err != nil {
		return Capabilities{}, err
	}
	decoders, err := e.query(ctx, "-decoders")
	if err != nil {
		return Capabilities{}, err
	}
	filters, err := e.query(ctx, "-filters")
	if err != nil {
		return Capabilities{}, err
	}
	// -hwaccels is best-effort so minimal fake scripts in unit tests that omit it still succeed.
	hwaccels, hwErr := e.query(ctx, "-hwaccels")
	if hwErr != nil && ctx.Err() != nil {
		return Capabilities{}, ctx.Err()
	}

	caps := Capabilities{
		VideoEncoders:    make([]CodecCapability, 0),
		AudioEncoders:    make([]CodecCapability, 0),
		HardwareDecoders: make([]CodecCapability, 0),
		SubtitleCopy:     make(map[string][]string),
		SubtitleBurn:     make([]string, 0),
	}
	caps.Containers = parseMuxers(muxers)

	videoNames, audioNames := parseEncoders(encoders)
	videoEntries := make([]CodecCapability, len(videoNames))
	videoSupported := make([]bool, len(videoNames))
	sem := make(chan struct{}, maxHardwareProbes)
	var wg sync.WaitGroup
	for i, name := range videoNames {
		entry := classifyCodec(name)
		videoEntries[i] = entry
		if !entry.Hardware {
			videoSupported[i] = true
			continue
		}
		wg.Add(1)
		go func(idx int, codec CodecCapability) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			videoSupported[idx] = e.runtimeEncoder(ctx, codec)
		}(i, entry)
	}
	wg.Wait()
	for i, entry := range videoEntries {
		if videoSupported[i] {
			caps.VideoEncoders = append(caps.VideoEncoders, entry)
		}
	}
	for _, name := range audioNames {
		caps.AudioEncoders = append(caps.AudioEncoders, classifyCodec(name))
	}

	// Deduplicate hardware backend probes across -decoders and -hwaccels.
	decoderNames := parseCodecNames(decoders)
	decoderSet := make(map[string]struct{}, len(decoderNames))
	var hwDecoderCandidates []CodecCapability
	backendSet := make(map[string]struct{})
	var uniqueBackends []string
	addBackend := func(backend string) {
		if backend == "" {
			return
		}
		if _, ok := backendSet[backend]; !ok {
			backendSet[backend] = struct{}{}
			uniqueBackends = append(uniqueBackends, backend)
		}
	}
	for _, name := range decoderNames {
		decoderSet[name] = struct{}{}
		entry := classifyDecoder(name)
		if entry.Hardware {
			hwDecoderCandidates = append(hwDecoderCandidates, entry)
			addBackend(entry.Backend)
		}
	}
	hwAccelBackends := parseHWAccels(hwaccels)
	for _, backend := range hwAccelBackends {
		addBackend(backend)
	}

	backendOK := make(map[string]bool, len(uniqueBackends))
	var backendMu sync.Mutex
	for _, backend := range uniqueBackends {
		wg.Add(1)
		go func(b string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			ok := e.runtimeHardware(ctx, b)
			backendMu.Lock()
			backendOK[b] = ok
			backendMu.Unlock()
		}(backend)
	}
	wg.Wait()

	seenDecoder := make(map[string]struct{})
	for _, entry := range hwDecoderCandidates {
		if !backendOK[entry.Backend] {
			continue
		}
		key := entry.Backend + ":" + entry.Codec
		if _, dup := seenDecoder[key]; dup {
			continue
		}
		seenDecoder[key] = struct{}{}
		caps.HardwareDecoders = append(caps.HardwareDecoders, entry)
	}
	for _, backend := range hwAccelBackends {
		if !backendOK[backend] {
			continue
		}
		added := false
		for _, codec := range hwAccelVideoCodecs {
			if _, ok := decoderSet[codec]; !ok {
				continue
			}
			key := backend + ":" + codec
			if _, dup := seenDecoder[key]; dup {
				added = true
				continue
			}
			seenDecoder[key] = struct{}{}
			caps.HardwareDecoders = append(caps.HardwareDecoders, CodecCapability{
				Name:     codec + "_" + backend,
				Codec:    codec,
				Hardware: true,
				Backend:  backend,
			})
			added = true
		}
		if !added {
			key := backend + ":"
			if _, dup := seenDecoder[key]; !dup {
				seenDecoder[key] = struct{}{}
				caps.HardwareDecoders = append(caps.HardwareDecoders, CodecCapability{
					Name:     backend,
					Codec:    "",
					Hardware: true,
					Backend:  backend,
				})
			}
		}
	}

	if containsFilter(filters, "subtitles") {
		caps.SubtitleBurn = []string{"ass", "ssa", "subrip", "webvtt", "mov_text"}
	}
	available := make(map[string]bool, len(caps.Containers))
	for _, name := range caps.Containers {
		available[name] = true
	}
	if available["mp4"] {
		caps.SubtitleCopy["mp4"] = []string{"mov_text"}
	}
	if available["mov"] {
		caps.SubtitleCopy["mov"] = []string{"mov_text"}
	}
	if available["webm"] {
		caps.SubtitleCopy["webm"] = []string{"webvtt"}
	}
	if available["matroska"] {
		caps.SubtitleCopy["matroska"] = []string{"ass", "ssa", "subrip", "webvtt", "mov_text", "dvd_subtitle", "hdmv_pgs_subtitle"}
	}
	if err := ctx.Err(); err != nil {
		return Capabilities{}, err
	}
	return caps, nil
}

func (e *Engine) query(ctx context.Context, flag string) (string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, capabilityQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(queryCtx, e.ffmpegPath, "-hide_banner", flag)
	platform.ConfigureCmd(cmd)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", fmt.Errorf("query ffmpeg %s: %w: %s", flag, err, strings.TrimSpace(string(output)))
	}
	return string(output), nil
}

func parseNames(output string, column int) []string {
	seen := make(map[string]struct{})
	var names []string
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) <= column || !strings.Contains(fields[0], ".") || !codecName.MatchString(fields[column]) {
			continue
		}
		if _, ok := seen[fields[column]]; ok {
			continue
		}
		seen[fields[column]] = struct{}{}
		names = append(names, fields[column])
	}
	return names
}

// parseEncoders parses `ffmpeg -encoders` in a single pass, routing 'V' to video
// encoders, 'A' to audio encoders, and ignoring 'S' (subtitle) encoders.
func parseEncoders(output string) (video []string, audio []string) {
	seenVideo := make(map[string]struct{})
	seenAudio := make(map[string]struct{})
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.Contains(fields[0], ".") || !codecName.MatchString(fields[1]) {
			continue
		}
		flags, name := fields[0], fields[1]
		switch flags[0] {
		case 'V':
			if _, ok := seenVideo[name]; !ok {
				seenVideo[name] = struct{}{}
				video = append(video, name)
			}
		case 'A':
			if _, ok := seenAudio[name]; !ok {
				seenAudio[name] = struct{}{}
				audio = append(audio, name)
			}
		}
	}
	return video, audio
}

func parseMuxers(output string) []string {
	found := make(map[string]struct{})
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.Contains(fields[0], "E") || !codecName.MatchString(fields[1]) {
			continue
		}
		name := fields[1]
		if _, allowed := allowedMediaMuxers[name]; !allowed {
			continue
		}
		found[name] = struct{}{}
	}
	names := make([]string, 0, len(found))
	prioritySeen := make(map[string]struct{}, len(priorityContainers))
	for _, name := range priorityContainers {
		if _, ok := found[name]; ok {
			names = append(names, name)
			prioritySeen[name] = struct{}{}
		}
	}
	rest := make([]string, 0, len(found)-len(names))
	for name := range found {
		if _, ok := prioritySeen[name]; !ok {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

func parseHWAccels(output string) []string {
	seen := make(map[string]struct{})
	var backends []string
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 1 {
			continue
		}
		name := strings.ToLower(fields[0])
		if _, ok := recognizedHWAccelBackends[name]; !ok {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		backends = append(backends, name)
	}
	return backends
}

func parseCodecNames(output string) []string { return parseNames(output, 1) }

func classifyCodec(name string) CodecCapability {
	entry := CodecCapability{Name: name, Codec: name}
	for _, suffix := range []struct{ suffix, backend string }{
		{"_videotoolbox", "videotoolbox"}, {"_nvenc", "nvenc"}, {"_qsv", "qsv"}, {"_amf", "amf"}, {"_vaapi", "vaapi"},
	} {
		if strings.HasSuffix(name, suffix.suffix) {
			entry.Hardware = true
			entry.Backend = suffix.backend
			entry.Codec = strings.TrimSuffix(name, suffix.suffix)
			break
		}
	}
	return entry
}

func classifyDecoder(name string) CodecCapability {
	entry := classifyCodec(name)
	if entry.Hardware {
		if entry.Backend == "nvenc" {
			entry.Backend = "cuda"
		}
		return entry
	}
	if strings.HasSuffix(name, "_cuvid") {
		entry.Hardware = true
		entry.Backend = "cuda"
		entry.Codec = strings.TrimSuffix(name, "_cuvid")
	}
	return entry
}

func (e *Engine) runtimeEncoder(ctx context.Context, codec CodecCapability) bool {
	if !codec.Hardware {
		return true
	}
	var args []string
	if codec.Backend == "vaapi" {
		args = []string{
			"-hide_banner", "-loglevel", "error",
			"-init_hw_device", "vaapi=va", "-filter_hw_device", "va",
			"-f", "lavfi", "-i", "color=c=black:s=256x256:r=1",
			"-vf", "format=nv12,hwupload",
			"-frames:v", "1", "-c:v", codec.Name, "-f", "null", "-",
		}
	} else {
		args = []string{
			"-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "color=c=black:s=256x256:r=1",
			"-pix_fmt", "yuv420p",
			"-frames:v", "1", "-c:v", codec.Name, "-f", "null", "-",
		}
	}
	return e.runProbe(ctx, args)
}

func (e *Engine) runtimeHardware(ctx context.Context, backend string) bool {
	device := backend
	if backend == "nvenc" {
		device = "cuda"
	}
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-init_hw_device", device + "=convertgo",
		"-f", "lavfi", "-i", "color=c=black:s=256x256:r=1",
		"-frames:v", "1", "-f", "null", "-",
	}
	return e.runProbe(ctx, args)
}

func (e *Engine) runProbe(ctx context.Context, args []string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, capabilityQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, e.ffmpegPath, args...)
	platform.ConfigureCmd(cmd)
	if err := cmd.Run(); err != nil {
		return false
	}
	return ctx.Err() == nil
}

func containsFilter(output, filter string) bool {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == filter {
			return true
		}
	}
	return false
}
