package main

import (
	"context"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// EncodeOptions are the user-selectable encoder settings.
type EncodeOptions struct {
	Device           string `json:"device"`             // cpu | nvidia
	Codec            string `json:"codec"`              // h264 | h265
	RateControl      string `json:"rate_control"`       // quality | bitrate
	Quality          int    `json:"quality"`            // CRF (cpu) / CQ (nvidia), lower = better
	BitrateKbps      int    `json:"bitrate_kbps"`       // used when RateControl == bitrate
	Preset           string `json:"preset"`             // cpu: ultrafast..veryslow, nvidia: p1..p7
	Profile          string `json:"profile"`            // auto | main | high (h264) / auto | main (h265)
	AudioBitrateKbps int    `json:"audio_bitrate_kbps"` // AAC bitrate
	FPS              int    `json:"fps"`                // 0 = keep source (split) / 30 (merge)
}

var (
	cpuPresets    = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow"}
	nvidiaPresets = []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7"}
)

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Normalize validates every field against a whitelist and fills defaults.
func (o *EncodeOptions) Normalize() {
	if o.Device != "nvidia" {
		o.Device = "cpu"
	}
	if o.Codec != "h265" {
		o.Codec = "h264"
	}
	if o.RateControl != "bitrate" && o.RateControl != "source" {
		o.RateControl = "quality"
	}

	if o.Device == "cpu" {
		if !contains(cpuPresets, o.Preset) {
			o.Preset = "medium"
		}
	} else if !contains(nvidiaPresets, o.Preset) {
		o.Preset = "p5"
	}

	if o.Quality <= 0 || o.Quality > 51 {
		switch {
		case o.Device == "cpu" && o.Codec == "h265":
			o.Quality = 24
		case o.Device == "cpu":
			o.Quality = 20
		default:
			o.Quality = 23
		}
	}
	if o.BitrateKbps < 100 || o.BitrateKbps > 200000 {
		o.BitrateKbps = 8000
	}

	allowedProfiles := []string{"auto", "main", "high"}
	if o.Codec == "h265" {
		allowedProfiles = []string{"auto", "main"}
	}
	if !contains(allowedProfiles, o.Profile) {
		o.Profile = "auto"
	}

	// 0 = keep the source audio (split only; merging replaces it with 192)
	if !contains([]int{0, 96, 128, 160, 192, 256, 320}, o.AudioBitrateKbps) {
		o.AudioBitrateKbps = 192
	}
	if !contains([]int{0, 24, 25, 30, 50, 60}, o.FPS) {
		o.FPS = 0
	}
}

func (o EncodeOptions) encoderName() string {
	switch {
	case o.Device == "nvidia" && o.Codec == "h265":
		return "hevc_nvenc"
	case o.Device == "nvidia":
		return "h264_nvenc"
	case o.Codec == "h265":
		return "libx265"
	default:
		return "libx264"
	}
}

// VideoArgs returns the ffmpeg video encoding arguments (options must be normalized).
func (o EncodeOptions) VideoArgs() []string {
	args := []string{"-c:v", o.encoderName(), "-preset", o.Preset}
	if o.Profile != "auto" {
		args = append(args, "-profile:v", o.Profile)
	}

	if o.RateControl == "quality" {
		q := strconv.Itoa(o.Quality)
		if o.Device == "cpu" {
			args = append(args, "-crf", q)
		} else {
			args = append(args, "-rc", "vbr", "-cq", q, "-b:v", "0")
		}
	} else {
		b := o.BitrateKbps
		args = append(args,
			"-b:v", strconv.Itoa(b)+"k",
			"-maxrate", strconv.Itoa(b*3/2)+"k",
			"-bufsize", strconv.Itoa(b*2)+"k",
		)
		if o.Device == "nvidia" {
			args = append(args, "-rc", "vbr")
		}
	}

	args = append(args, "-pix_fmt", "yuv420p")
	if o.Codec == "h265" {
		args = append(args, "-tag:v", "hvc1") // required for Apple / TikTok compatibility
		if o.Device == "cpu" {
			args = append(args, "-x265-params", "log-level=error")
		}
	}
	return args
}

func (o EncodeOptions) AudioArgs() []string {
	return []string{"-c:a", "aac", "-b:a", strconv.Itoa(o.AudioBitrateKbps) + "k"}
}

// ---- NVENC capability detection ----

type Capabilities struct {
	NvencH264 bool `json:"nvenc_h264"`
	NvencH265 bool `json:"nvenc_h265"`
}

var (
	capsOnce sync.Once
	caps     Capabilities
)

func testEncoder(name string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-v", "error",
		"-f", "lavfi", "-i", "color=c=black:s=640x360:d=0.2",
		"-pix_fmt", "yuv420p", "-c:v", name, "-f", "null", "-")
	return cmd.Run() == nil
}

func GetCapabilities() Capabilities {
	capsOnce.Do(func() {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); caps.NvencH264 = testEncoder("h264_nvenc") }()
		go func() { defer wg.Done(); caps.NvencH265 = testEncoder("hevc_nvenc") }()
		wg.Wait()
	})
	return caps
}
