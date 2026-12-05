package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"ConvertGo/internal/platform"
)

const (
	probeTimeout        = 30 * time.Second
	maxConcurrentProbes = 4
	probeCacheTTL       = 15 * time.Second
	maxProbeCacheSize   = 256
	maxProbeStderrBytes = 8 * 1024
)

type MediaInfo struct {
	Path            string       `json:"path"`
	Name            string       `json:"name"`
	Container       string       `json:"container"`
	DurationSeconds float64      `json:"durationSeconds"`
	SizeBytes       int64        `json:"sizeBytes"`
	Streams         []StreamInfo `json:"streams"`
}

type StreamInfo struct {
	Index      int    `json:"index"`
	Type       string `json:"type"`
	Codec      string `json:"codec"`
	Language   string `json:"language"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	FrameRate  string `json:"frameRate"`
	SampleRate string `json:"sampleRate"`
	Channels   int    `json:"channels"`
}

type probeOutput struct {
	Streams []struct {
		Index       int               `json:"index"`
		CodecType   string            `json:"codec_type"`
		CodecName   string            `json:"codec_name"`
		Width       int               `json:"width"`
		Height      int               `json:"height"`
		FrameRate   string            `json:"r_frame_rate"`
		SampleRate  string            `json:"sample_rate"`
		Channels    int               `json:"channels"`
		Tags        map[string]string `json:"tags"`
		Disposition struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
	Format struct {
		Name     string `json:"format_name"`
		Duration string `json:"duration"`
	} `json:"format"`
}

type probeCacheKey struct {
	ffprobePath    string
	ffprobeSize    int64
	ffprobeModTime int64
	absPath        string
	fileSize       int64
	fileModTime    int64
}

type probeCacheEntry struct {
	info      MediaInfo
	expiresAt time.Time
}

var (
	probeSem     = make(chan struct{}, maxConcurrentProbes)
	probeCacheMu sync.Mutex
	probeCache   = make(map[probeCacheKey]probeCacheEntry)
)

var disallowedProtocols = map[string]struct{}{
	"async": {}, "bluray": {}, "cache": {}, "concat": {}, "concatf": {},
	"crypto": {}, "data": {}, "dvd": {}, "fd": {}, "file": {},
	"ftp": {}, "gopher": {}, "gophers": {}, "hls": {}, "http": {},
	"httpproxy": {}, "https": {}, "ipfs": {}, "ipns": {}, "libsmbclient": {},
	"libssh": {}, "mms": {}, "mmsh": {}, "mmst": {}, "pipe": {},
	"prompeg": {}, "rist": {}, "rtmp": {}, "rtmpe": {}, "rtmps": {},
	"rtmpt": {}, "rtmpte": {}, "rtmpts": {}, "rtp": {}, "rtsp": {},
	"rtsps": {}, "sctp": {}, "sftp": {}, "smb": {}, "srt": {},
	"srtp": {}, "subfile": {}, "tcp": {}, "tee": {}, "tls": {},
	"udp": {}, "udplite": {}, "unix": {}, "zmq": {},
}

func Probe(ctx context.Context, ffprobePath, inputPath string) (MediaInfo, error) {
	if ctx == nil {
		return MediaInfo{}, errors.New("context is required")
	}
	if strings.TrimSpace(ffprobePath) == "" {
		return MediaInfo{}, errors.New("ffprobe path is required")
	}
	if err := rejectRemoteInput(inputPath); err != nil {
		return MediaInfo{}, err
	}
	abs, err := filepath.Abs(inputPath)
	if err != nil {
		return MediaInfo{}, fmt.Errorf("resolve input path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return MediaInfo{}, fmt.Errorf("stat input: %w", err)
	}
	if !info.Mode().IsRegular() {
		return MediaInfo{}, errors.New("input must be a local regular file")
	}

	cacheKey := makeProbeCacheKey(ffprobePath, abs, info)
	if cached, ok := lookupProbeCache(cacheKey); ok {
		return cached, nil
	}

	select {
	case probeSem <- struct{}{}:
		defer func() { <-probeSem }()
	case <-ctx.Done():
		return MediaInfo{}, ctx.Err()
	}

	if cached, ok := lookupProbeCache(cacheKey); ok {
		return cached, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		probeCtx,
		ffprobePath,
		"-v", "error",
		"-show_entries", "format=format_name,duration:stream=index,codec_type,codec_name,width,height,r_frame_rate,sample_rate,channels:stream_tags=language:stream_disposition=attached_pic",
		"-of", "json",
		abs,
	)
	platform.ConfigureCmd(cmd)
	var stdout bytes.Buffer
	stderr := newTailWriter(maxProbeStderrBytes)
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return MediaInfo{}, ctx.Err()
		}
		if probeCtx.Err() != nil {
			return MediaInfo{}, fmt.Errorf("ffprobe timed out: %w", probeCtx.Err())
		}
		if detail := stderr.String(); detail != "" {
			return MediaInfo{}, fmt.Errorf("ffprobe input: %w: %s", err, detail)
		}
		return MediaInfo{}, fmt.Errorf("ffprobe input: %w", err)
	}
	parsed, err := parseProbeOutput(stdout.Bytes())
	if err != nil {
		return MediaInfo{}, err
	}
	parsed.Path, parsed.Name, parsed.SizeBytes = abs, filepath.Base(abs), info.Size()
	storeProbeCache(cacheKey, parsed)
	return cloneMediaInfo(parsed), nil
}

func makeProbeCacheKey(ffprobePath, absPath string, fileInfo os.FileInfo) probeCacheKey {
	key := probeCacheKey{
		ffprobePath: ffprobePath,
		absPath:     absPath,
		fileSize:    fileInfo.Size(),
		fileModTime: fileInfo.ModTime().UnixNano(),
	}
	resolved := ffprobePath
	if info, err := os.Stat(resolved); err == nil {
		key.ffprobeSize = info.Size()
		key.ffprobeModTime = info.ModTime().UnixNano()
	} else if lookedUp, err := exec.LookPath(ffprobePath); err == nil {
		key.ffprobePath = lookedUp
		if info, err := os.Stat(lookedUp); err == nil {
			key.ffprobeSize = info.Size()
			key.ffprobeModTime = info.ModTime().UnixNano()
		}
	}
	return key
}

func lookupProbeCache(key probeCacheKey) (MediaInfo, bool) {
	now := time.Now()
	probeCacheMu.Lock()
	defer probeCacheMu.Unlock()
	entry, ok := probeCache[key]
	if !ok {
		return MediaInfo{}, false
	}
	if now.After(entry.expiresAt) {
		delete(probeCache, key)
		return MediaInfo{}, false
	}
	return cloneMediaInfo(entry.info), true
}

func storeProbeCache(key probeCacheKey, info MediaInfo) {
	now := time.Now()
	probeCacheMu.Lock()
	defer probeCacheMu.Unlock()
	if len(probeCache) >= maxProbeCacheSize {
		for k, v := range probeCache {
			if now.After(v.expiresAt) {
				delete(probeCache, k)
			}
		}
		if len(probeCache) >= maxProbeCacheSize {
			clear(probeCache)
		}
	}
	probeCache[key] = probeCacheEntry{
		info:      cloneMediaInfo(info),
		expiresAt: now.Add(probeCacheTTL),
	}
}

func cloneMediaInfo(info MediaInfo) MediaInfo {
	if len(info.Streams) > 0 {
		streams := make([]StreamInfo, len(info.Streams))
		copy(streams, info.Streams)
		info.Streams = streams
	} else if info.Streams != nil {
		info.Streams = []StreamInfo{}
	}
	return info
}

func rejectRemoteInput(inputPath string) error {
	if strings.TrimSpace(inputPath) == "" || strings.IndexByte(inputPath, 0) >= 0 {
		return errors.New("input path is required")
	}
	if idx := strings.Index(inputPath, "://"); idx > 0 && isURLScheme(inputPath[:idx]) {
		return errors.New("only local file inputs are supported")
	}
	if colon := strings.IndexByte(inputPath, ':'); colon > 0 {
		// Allow single-letter Windows drive paths such as C:\video.mp4 or C:/video.mp4.
		if colon == 1 && isASCIIAlpha(inputPath[0]) {
			return nil
		}
		prefix := inputPath[:colon]
		if !strings.ContainsAny(prefix, `/\`) {
			if _, disallowed := disallowedProtocols[strings.ToLower(prefix)]; disallowed {
				return errors.New("only local file inputs are supported")
			}
		}
	}
	return nil
}

func isURLScheme(s string) bool {
	if len(s) == 0 || !isASCIIAlpha(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !isASCIIAlpha(c) && !(c >= '0' && c <= '9') && c != '+' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func parseProbeOutput(output []byte) (MediaInfo, error) {
	var raw probeOutput
	if err := json.Unmarshal(output, &raw); err != nil {
		return MediaInfo{}, fmt.Errorf("decode ffprobe output: %w", err)
	}
	info := MediaInfo{Container: raw.Format.Name}
	rawDuration := strings.TrimSpace(raw.Format.Duration)
	if rawDuration != "" && !strings.EqualFold(rawDuration, "N/A") {
		duration, err := strconv.ParseFloat(rawDuration, 64)
		if err != nil || math.IsInf(duration, 0) || math.IsNaN(duration) {
			return MediaInfo{}, fmt.Errorf("invalid media duration %q", raw.Format.Duration)
		}
		if duration < 0 {
			duration = 0
		}
		info.DurationSeconds = duration
	}
	info.Streams = make([]StreamInfo, 0, len(raw.Streams))
	for _, stream := range raw.Streams {
		typ := stream.CodecType
		if typ == "video" && stream.Disposition.AttachedPic == 1 {
			typ = "attached_pic"
		}
		if typ != "video" && typ != "audio" && typ != "subtitle" && typ != "data" && typ != "attached_pic" {
			continue
		}
		info.Streams = append(info.Streams, StreamInfo{
			Index: stream.Index, Type: typ, Codec: stream.CodecName,
			Language: stream.Tags["language"], Width: stream.Width, Height: stream.Height,
			FrameRate: stream.FrameRate, SampleRate: stream.SampleRate, Channels: stream.Channels,
		})
	}
	return info, nil
}

func ValidateLocalPath(inputPath string) error {
	return rejectRemoteInput(inputPath)
}

type tailWriter struct {
	max       int
	buf       []byte
	truncated bool
}

func newTailWriter(max int) *tailWriter {
	return &tailWriter{max: max}
}

func (t *tailWriter) Write(p []byte) (int, error) {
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

func (t *tailWriter) String() string {
	s := strings.TrimSpace(string(t.buf))
	if t.truncated && s != "" {
		return "... " + s
	}
	return s
}
