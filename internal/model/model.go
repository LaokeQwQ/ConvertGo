package model

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"ConvertGo/internal/config"
)

type JobMode string

const (
	JobModeIndividual  JobMode = "individual"
	JobModeConcatenate JobMode = "concatenate"
)

type SubtitleMode string

const (
	SubtitleModeNone SubtitleMode = "none"
	SubtitleModeCopy SubtitleMode = "copy"
	SubtitleModeBurn SubtitleMode = "burn"
)

type JobState string

const (
	JobQueued    JobState = "queued"
	JobProbing   JobState = "probing"
	JobRunning   JobState = "running"
	JobCompleted JobState = "completed"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

type CropRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type JobSpec struct {
	Inputs             []string          `json:"inputs"`
	OutputPath         string            `json:"outputPath"`
	Mode               JobMode           `json:"mode"`
	Profile            config.Profile    `json:"profile"`
	VideoStream        *int              `json:"videoStream,omitempty"`
	AudioStreams       []int             `json:"audioStreams"`
	SubtitleStream     *int              `json:"subtitleStream,omitempty"`
	SubtitleMode       SubtitleMode      `json:"subtitleMode"`
	TrimStart          time.Duration     `json:"trimStart"`
	TrimEnd            time.Duration     `json:"trimEnd"`
	Crop               *CropRect         `json:"crop,omitempty"`
	Width              int               `json:"width"`
	Height             int               `json:"height"`
	FrameRate          string            `json:"frameRate"`
	Deinterlace        bool              `json:"deinterlace"`
	HardwareDecode     string            `json:"hardwareDecode"`
	EncoderOptions     map[string]string `json:"encoderOptions"`
	OverwriteConfirmed bool              `json:"overwriteConfirmed"`

	// Internal resolved metadata populated from ffprobe before FFmpeg execution.
	// Excluded from JSON/Wails serialization.
	SubtitleOrdinal *int  `json:"-"`
	HasVideoInput   *bool `json:"-"`
	HasAudioInput   *bool `json:"-"`
}

func (s *JobSpec) ApplyDefaults() {
	if s.Mode == "" {
		s.Mode = JobModeIndividual
	}
	if s.SubtitleMode == "" {
		s.SubtitleMode = SubtitleModeNone
	}
	if s.HardwareDecode == "" {
		s.HardwareDecode = "auto"
	}
	s.FrameRate = strings.TrimSpace(s.FrameRate)
}

func (s JobSpec) Validate() error {
	s.ApplyDefaults()
	if s.Mode != JobModeIndividual && s.Mode != JobModeConcatenate {
		return fmt.Errorf("unsupported job mode %q", s.Mode)
	}
	if len(s.Inputs) == 0 || (s.Mode == JobModeIndividual && len(s.Inputs) != 1) || (s.Mode == JobModeConcatenate && len(s.Inputs) < 2) {
		return errors.New("individual jobs require one input; concatenate jobs require at least two")
	}
	for i, input := range s.Inputs {
		if strings.TrimSpace(input) == "" || strings.IndexByte(input, 0) >= 0 {
			return fmt.Errorf("input %d is empty or contains NUL", i)
		}
	}
	if strings.TrimSpace(s.OutputPath) == "" || strings.IndexByte(s.OutputPath, 0) >= 0 {
		return errors.New("output path is required")
	}
	if s.TrimStart < 0 || s.TrimEnd < 0 || (s.TrimEnd != 0 && s.TrimEnd <= s.TrimStart) {
		return errors.New("trim end must be zero or greater than trim start")
	}
	if s.Crop != nil {
		if s.Crop.X < 0 || s.Crop.Y < 0 || s.Crop.Width <= 0 || s.Crop.Height <= 0 || s.Crop.Width%2 != 0 || s.Crop.Height%2 != 0 {
			return errors.New("crop requires nonnegative offsets and positive even dimensions")
		}
		if s.Crop.Width > math.MaxInt-s.Crop.X || s.Crop.Height > math.MaxInt-s.Crop.Y {
			return errors.New("crop rectangle overflows valid dimensions")
		}
	}
	if !validScaleDimensions(s.Width, s.Height) {
		return errors.New("output width and height must both be zero, or positive even integers (or -2 on one axis to preserve aspect ratio)")
	}
	if s.FrameRate != "" && !validFrameRate(s.FrameRate) {
		return errors.New("invalid frame rate")
	}
	if s.VideoStream != nil && *s.VideoStream < 0 || s.SubtitleStream != nil && *s.SubtitleStream < 0 || s.SubtitleOrdinal != nil && *s.SubtitleOrdinal < 0 {
		return errors.New("stream indexes must be nonnegative")
	}
	for _, index := range s.AudioStreams {
		if index < 0 {
			return errors.New("audio stream indexes must be nonnegative")
		}
	}
	if s.HardwareDecode != "off" && s.HardwareDecode != "auto" && !strings.HasPrefix(s.HardwareDecode, "backend:") {
		return errors.New("hardware decode must be off, auto, or backend:<name>")
	}
	if strings.HasPrefix(s.HardwareDecode, "backend:") && strings.TrimSpace(strings.TrimPrefix(s.HardwareDecode, "backend:")) == "" {
		return errors.New("hardware backend name is required")
	}
	if s.SubtitleMode != SubtitleModeNone && s.SubtitleMode != SubtitleModeCopy && s.SubtitleMode != SubtitleModeBurn {
		return fmt.Errorf("unsupported subtitle mode %q", s.SubtitleMode)
	}
	if s.SubtitleMode != SubtitleModeNone && s.SubtitleStream == nil {
		return errors.New("subtitle stream is required for copy or burn mode")
	}
	if err := s.Profile.Validate(); err != nil {
		return err
	}
	videoEnc := strings.TrimSpace(s.Profile.VideoEncoder)
	audioEnc := strings.TrimSpace(s.Profile.AudioEncoder)
	if videoEnc == "" && audioEnc == "" {
		return errors.New("profile must specify at least one video or audio encoder")
	}
	if videoEnc == "copy" {
		if s.Crop != nil || s.Width != 0 || s.Height != 0 || s.FrameRate != "" || s.Deinterlace || s.SubtitleMode == SubtitleModeBurn {
			return errors.New("video stream copy cannot be combined with crop, scale, frame rate, deinterlace, or subtitle burn-in")
		}
	}
	if s.Mode == JobModeConcatenate && (videoEnc == "copy" || audioEnc == "copy") {
		return errors.New("stream copy cannot be used in concatenate mode")
	}
	for _, options := range []map[string]string{s.Profile.VideoOptions, s.Profile.AudioOptions, s.EncoderOptions} {
		if err := validateEncoderOptions(options); err != nil {
			return err
		}
	}
	return nil
}

func validScaleDimensions(width, height int) bool {
	if width == 0 && height == 0 {
		return true
	}
	if width == 0 || height == 0 {
		return false
	}
	if width == -2 && height == -2 {
		return false
	}
	return validScaleAxis(width) && validScaleAxis(height)
}

func validScaleAxis(v int) bool {
	return v == -2 || (v >= 2 && v%2 == 0)
}

func validateEncoderOptions(options map[string]string) error {
	if len(options) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(options))
	for key, value := range options {
		if strings.TrimSpace(key) == "" || strings.IndexByte(key, 0) >= 0 || strings.IndexByte(value, 0) >= 0 {
			return errors.New("encoder options require nonempty keys and NUL-free values")
		}
		if isReservedEncoderOption(key) {
			return fmt.Errorf("encoder option %q is reserved", key)
		}
		normalized := normalizeOptionKey(key)
		if _, dup := seen[normalized]; dup {
			return fmt.Errorf("encoder option %q duplicates another option", key)
		}
		seen[normalized] = struct{}{}
	}
	return nil
}

func normalizeOptionKey(key string) string {
	return strings.ToLower(strings.TrimLeft(strings.TrimSpace(key), "-"))
}

func isReservedEncoderOption(key string) bool {
	return config.IsReservedEncoderOption(key)
}

func validFrameRate(rate string) bool {
	if rate == "" || strings.TrimSpace(rate) != rate {
		return false
	}
	parts := strings.Split(rate, "/")
	if len(parts) == 2 {
		if !isASCIIUnsignedDigits(parts[0]) || !isASCIIUnsignedDigits(parts[1]) {
			return false
		}
		numerator, nErr := strconv.ParseInt(parts[0], 10, 64)
		denominator, dErr := strconv.ParseInt(parts[1], 10, 64)
		return nErr == nil && dErr == nil && numerator > 0 && denominator > 0
	}
	if len(parts) != 1 {
		return false
	}
	dotParts := strings.Split(rate, ".")
	if len(dotParts) == 1 {
		if !isASCIIUnsignedDigits(dotParts[0]) {
			return false
		}
	} else if len(dotParts) == 2 {
		if !isASCIIUnsignedDigits(dotParts[0]) || !isASCIIUnsignedDigits(dotParts[1]) {
			return false
		}
	} else {
		return false
	}
	value, err := strconv.ParseFloat(rate, 64)
	return err == nil && value > 0 && !math.IsInf(value, 0) && !math.IsNaN(value)
}

func isASCIIUnsignedDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

type Progress struct {
	Frame         int64         `json:"frame"`
	OutTime       time.Duration `json:"outTime"`
	TotalDuration time.Duration `json:"totalDuration"`
	Speed         float64       `json:"speed"`
}

type Job struct {
	ID              string   `json:"id"`
	Spec            JobSpec  `json:"spec"`
	State           JobState `json:"state"`
	Progress        Progress `json:"progress"`
	Error           string   `json:"error"`
	InputSizeBytes  int64    `json:"inputSizeBytes,omitempty"`
	OutputSizeBytes int64    `json:"outputSizeBytes,omitempty"`
	ElapsedMs       int64    `json:"elapsedMs,omitempty"`
}
