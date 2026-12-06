package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ConvertGo/internal/config"
)

func validSpec() JobSpec {
	return JobSpec{Mode: JobModeIndividual, Inputs: []string{"input.mp4"}, OutputPath: "out.mp4", Profile: config.Profile{ID: "p", Name: "P", Container: "mp4", VideoEncoder: "libx264", AudioEncoder: "aac"}, SubtitleMode: SubtitleModeNone}
}

func TestValidateJobSpecDefaultsAndInputCounts(t *testing.T) {
	spec := validSpec()
	spec.Mode = ""
	spec.HardwareDecode = ""
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	spec.ApplyDefaults()
	if spec.Mode != JobModeIndividual || spec.HardwareDecode != "auto" || spec.SubtitleMode != SubtitleModeNone {
		t.Fatalf("defaults = mode:%q hardware:%q subtitle:%q", spec.Mode, spec.HardwareDecode, spec.SubtitleMode)
	}
	spec = validSpec()
	spec.Inputs = []string{"one.mp4", "two.mp4"}
	if err := spec.Validate(); err == nil {
		t.Fatal("individual mode accepted multiple inputs")
	}
	spec = validSpec()
	spec.Mode = JobModeConcatenate
	if err := spec.Validate(); err == nil {
		t.Fatal("concatenate mode accepted fewer than two inputs")
	}
	spec.Inputs = []string{"one.mp4", "two.mp4"}
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid concatenate spec rejected: %v", err)
	}
}

func TestValidateJobSpecRejectsInvalidTrimCropAndScale(t *testing.T) {
	spec := validSpec()
	spec.TrimStart, spec.TrimEnd = 5*time.Second, 4*time.Second
	if err := spec.Validate(); err == nil {
		t.Fatal("reversed trim range accepted")
	}
	spec = validSpec()
	spec.Crop = &CropRect{X: 0, Y: 0, Width: 101, Height: 100}
	if err := spec.Validate(); err == nil {
		t.Fatal("odd crop width accepted")
	}
	spec = validSpec()
	spec.Width = 320
	if err := spec.Validate(); err == nil {
		t.Fatal("only one output dimension accepted")
	}
}

func TestValidateJobSpecRequiresSubtitleStreamForSubtitleModes(t *testing.T) {
	spec := validSpec()
	spec.SubtitleMode = SubtitleModeCopy
	if err := spec.Validate(); err == nil {
		t.Fatal("subtitle copy without a stream accepted")
	}
	stream := 2
	spec.SubtitleStream = &stream
	if err := spec.Validate(); err != nil {
		t.Fatalf("subtitle copy with selected stream rejected: %v", err)
	}
}

func TestEncoderOptionsRejectReservedKeys(t *testing.T) {
	for _, key := range []string{
		"i", "map", "progress", "y", "filter_complex", "output", "protocol_whitelist",
		"vcodec", "acodec", "scodec", "vn", "an", "sn", "dn",
		"vstats_file", "passlogfile", "sdp_file", "filter_script", "dump_attachment",
		"---", "  -i  ", "--filter_complex_script",
	} {
		spec := validSpec()
		spec.EncoderOptions = map[string]string{key: "x"}
		if err := spec.Validate(); err == nil {
			t.Errorf("reserved option key %q accepted", key)
		}
	}
}

func TestEncoderOptionsRejectDuplicateNormalizedKeys(t *testing.T) {
	spec := validSpec()
	spec.EncoderOptions = map[string]string{"-crf": "20", "crf": "23"}
	if err := spec.Validate(); err == nil {
		t.Fatal("duplicate normalized keys in EncoderOptions accepted")
	}

	spec = validSpec()
	spec.Profile.VideoOptions = map[string]string{"--Preset": "fast", "preset": "slow"}
	if err := spec.Validate(); err == nil {
		t.Fatal("duplicate normalized keys in VideoOptions accepted")
	}

	spec = validSpec()
	spec.Profile.AudioOptions = map[string]string{"-b:a": "128k", "b:a": "192k"}
	if err := spec.Validate(); err == nil {
		t.Fatal("duplicate normalized keys in AudioOptions accepted")
	}
}

func TestValidateJobSpecStreamCopyRules(t *testing.T) {
	spec := validSpec()
	spec.Profile.VideoEncoder = "copy"
	spec.Profile.AudioEncoder = "copy"
	if err := spec.Validate(); err != nil {
		t.Fatalf("clean stream copy rejected: %v", err)
	}

	// Subtitle copy is compatible with video stream copy.
	sub := 2
	spec.SubtitleMode = SubtitleModeCopy
	spec.SubtitleStream = &sub
	if err := spec.Validate(); err != nil {
		t.Fatalf("stream copy with subtitle copy rejected: %v", err)
	}

	incompatible := []struct {
		name   string
		mutate func(*JobSpec)
	}{
		{"crop", func(s *JobSpec) { s.Crop = &CropRect{X: 0, Y: 0, Width: 320, Height: 180} }},
		{"scale positive", func(s *JobSpec) { s.Width, s.Height = 640, 360 }},
		{"scale -2", func(s *JobSpec) { s.Width, s.Height = -2, 720 }},
		{"frameRate", func(s *JobSpec) { s.FrameRate = "24" }},
		{"deinterlace", func(s *JobSpec) { s.Deinterlace = true }},
		{"subtitle burn", func(s *JobSpec) {
			idx := 2
			s.SubtitleMode = SubtitleModeBurn
			s.SubtitleStream = &idx
		}},
		{"concat video copy", func(s *JobSpec) {
			s.Mode = JobModeConcatenate
			s.Inputs = []string{"a.mp4", "b.mp4"}
		}},
		{"concat audio copy", func(s *JobSpec) {
			s.Mode = JobModeConcatenate
			s.Inputs = []string{"a.mp4", "b.mp4"}
			s.Profile.VideoEncoder = "libx264"
			s.Profile.AudioEncoder = "copy"
		}},
	}
	for _, tc := range incompatible {
		t.Run(tc.name, func(t *testing.T) {
			s := validSpec()
			s.Profile.VideoEncoder = "copy"
			s.Profile.AudioEncoder = "copy"
			tc.mutate(&s)
			if err := s.Validate(); err == nil {
				t.Fatalf("expected error for %s with stream copy", tc.name)
			}
		})
	}
}

func TestValidateJobSpecScaleDimensions(t *testing.T) {
	validCases := [][2]int{
		{0, 0}, {640, 360}, {1280, -2}, {-2, 720}, {2, 2},
	}
	for _, dim := range validCases {
		spec := validSpec()
		spec.Width, spec.Height = dim[0], dim[1]
		if err := spec.Validate(); err != nil {
			t.Errorf("scale (%d, %d) rejected: %v", dim[0], dim[1], err)
		}
	}
	invalidCases := [][2]int{
		{320, 0}, {0, 240}, {-2, 0}, {0, -2}, {-2, -2},
		{321, 180}, {320, 181}, {-1, 720}, {-4, 720}, {1, 2},
	}
	for _, dim := range invalidCases {
		spec := validSpec()
		spec.Width, spec.Height = dim[0], dim[1]
		if err := spec.Validate(); err == nil {
			t.Errorf("invalid scale (%d, %d) accepted", dim[0], dim[1])
		}
	}
}

func TestValidateJobSpecCropOverflowAndFrameRate(t *testing.T) {
	spec := validSpec()
	spec.Crop = &CropRect{X: int(^uint(0)>>1) - 2, Y: 0, Width: 4, Height: 4}
	if err := spec.Validate(); err == nil {
		t.Fatal("overflowing crop rectangle accepted")
	}

	for _, validFPS := range []string{"", "   ", "24", " 29.97 ", " 30000/1001 ", "60"} {
		spec := validSpec()
		spec.FrameRate = validFPS
		if err := spec.Validate(); err != nil {
			t.Errorf("valid fps %q rejected: %v", validFPS, err)
		}
		spec.ApplyDefaults()
		if spec.FrameRate != "" && (spec.FrameRate[0] == ' ' || spec.FrameRate[len(spec.FrameRate)-1] == ' ') {
			t.Errorf("ApplyDefaults did not trim FrameRate: %q", spec.FrameRate)
		}
	}
	for _, invalidFPS := range []string{"24.", ".5", "30.5/1", "0", "0/1", "30/0", "-24", "1/2/3", "abc"} {
		spec := validSpec()
		spec.FrameRate = invalidFPS
		if err := spec.Validate(); err == nil {
			t.Errorf("invalid fps %q accepted", invalidFPS)
		}
	}

	spec = validSpec()
	spec.Profile.VideoEncoder = ""
	spec.Profile.AudioEncoder = ""
	if err := spec.Validate(); err == nil {
		t.Fatal("profile with neither video nor audio encoder accepted")
	}
}

func TestValidateJobSpecRejectsInvalidHardwareDecodeAndInput(t *testing.T) {
	spec := validSpec()
	spec.HardwareDecode = "backend:"
	if err := spec.Validate(); err == nil {
		t.Fatal("empty hardware backend accepted")
	}
	spec = validSpec()
	spec.Inputs[0] = "\x00"
	if err := spec.Validate(); err == nil {
		t.Fatal("NUL-containing input accepted")
	}
}

func TestJobMetricsJSONOmitEmptyAndCamelCase(t *testing.T) {
	empty := Job{ID: "j1", Spec: validSpec(), State: JobQueued}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(raw)
	for _, key := range []string{"inputSizeBytes", "outputSizeBytes", "elapsedMs"} {
		if strings.Contains(encoded, key) {
			t.Errorf("zero-value job JSON should omit %q, got %s", key, encoded)
		}
	}

	populated := Job{
		ID:              "j2",
		Spec:            validSpec(),
		State:           JobCompleted,
		InputSizeBytes:  1048576,
		OutputSizeBytes: 524288,
		ElapsedMs:       4321,
	}
	raw, err = json.Marshal(populated)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip["inputSizeBytes"] != float64(1048576) ||
		roundTrip["outputSizeBytes"] != float64(524288) ||
		roundTrip["elapsedMs"] != float64(4321) {
		t.Fatalf("unexpected job metrics JSON: %s", raw)
	}
}
