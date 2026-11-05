package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type ProbeResult struct {
	Duration float64 `json:"duration"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	HasAudio bool    `json:"has_audio"`
}

type ffprobeJSON struct {
	Streams []struct {
		CodecType string `json:"codec_type"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

func ProbeVideo(filePath string) (*ProbeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-show_entries", "format=duration:stream=index,codec_type,width,height",
		"-of", "json",
		filePath,
	)

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("ffprobe failed: %w", err)
	}

	var data ffprobeJSON
	if err := json.Unmarshal(out, &data); err != nil {
		return nil, fmt.Errorf("cannot parse ffprobe output: %w", err)
	}

	res := &ProbeResult{}
	if dur, err := strconv.ParseFloat(data.Format.Duration, 64); err == nil {
		res.Duration = dur
	}
	for _, s := range data.Streams {
		if s.CodecType == "video" && res.Width == 0 {
			res.Width = s.Width
			res.Height = s.Height
		}
		if s.CodecType == "audio" {
			res.HasAudio = true
		}
	}
	return res, nil
}

// uniquePath returns dir/base+ext, adding _2, _3... if it already exists so that
// the source video (or earlier results) are never overwritten.
func uniquePath(dir, base, ext string) string {
	p := filepath.Join(dir, base+ext)
	for i := 2; ; i++ {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			return p
		}
		p = filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, i, ext))
	}
}

// resolveOutDir: empty => the folder of the (first) source video.
func resolveOutDir(requested, firstSource string) (string, error) {
	dir := strings.TrimSpace(requested)
	if dir == "" {
		dir = filepath.Dir(firstSource)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("cannot use output folder: %w", err)
	}
	return dir, nil
}

type SplitRequest struct {
	Path   string        `json:"path"`
	Mode   string        `json:"mode"` // copy | encode
	OutDir string        `json:"out_dir"`
	Encode EncodeOptions `json:"encode"`
}

type MergeRequest struct {
	Paths  []string      `json:"paths"`
	Mode   string        `json:"mode"` // horizontal | vertical
	Size   string        `json:"size"` // e.g. 1920x1080
	OutDir string        `json:"out_dir"`
	Encode EncodeOptions `json:"encode"`
}

func ExecuteSplit(ctx context.Context, job *Job, req SplitRequest) ([]string, error) {
	probe, err := ProbeVideo(req.Path)
	if err != nil {
		return nil, err
	}
	if probe.Duration <= 0 {
		return nil, fmt.Errorf("invalid video duration: %v", probe.Duration)
	}
	outDir, err := resolveOutDir(req.OutDir, req.Path)
	if err != nil {
		return nil, err
	}
	req.Encode.Normalize()

	const maxSegmentSec = 3540.0 // 59 min, 1 min safety margin under TikTok's 1 h limit
	numSegments := int(math.Ceil(probe.Duration / maxSegmentSec))
	if numSegments < 1 {
		numSegments = 1
	}
	segLen := probe.Duration / float64(numSegments)

	baseName := strings.TrimSuffix(filepath.Base(req.Path), filepath.Ext(req.Path))
	var outputFiles []string

	for i := 0; i < numSegments; i++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		startTime := float64(i) * segLen
		duration := segLen
		if i == numSegments-1 {
			duration = probe.Duration - startTime
		}

		outPath := uniquePath(outDir, fmt.Sprintf("%s_part%02d", baseName, i+1), ".mp4")

		args := []string{
			"-y",
			"-ss", fmt.Sprintf("%.3f", startTime),
			"-t", fmt.Sprintf("%.3f", duration),
			"-i", req.Path,
			"-map", "0:v:0", "-map", "0:a:0?",
		}
		if req.Mode == "encode" {
			args = append(args, req.Encode.VideoArgs()...)
			if req.Encode.FPS > 0 {
				args = append(args, "-r", strconv.Itoa(req.Encode.FPS))
			}
			args = append(args, req.Encode.AudioArgs()...)
		} else {
			args = append(args, "-c", "copy", "-avoid_negative_ts", "make_zero")
		}
		args = append(args, "-movflags", "+faststart", "-progress", "pipe:1", outPath)

		idx := i
		err := runFFmpegWithProgress(ctx, job, args, duration, func(segPercent float64) {
			overall := (float64(idx) + segPercent) / float64(numSegments) * 100
			job.UpdateProgress(overall, fmt.Sprintf("Processing part %d of %d", idx+1, numSegments))
		})
		if err != nil {
			_ = os.Remove(outPath)
			return nil, err
		}
		outputFiles = append(outputFiles, outPath)
	}

	return outputFiles, nil
}

func parseSize(s string, def string) (int, int) {
	if s == "" {
		s = def
	}
	parts := strings.Split(s, "x")
	if len(parts) == 2 {
		w, e1 := strconv.Atoi(parts[0])
		h, e2 := strconv.Atoi(parts[1])
		if e1 == nil && e2 == nil && w >= 128 && h >= 128 && w <= 7680 && h <= 7680 && w%2 == 0 && h%2 == 0 {
			return w, h
		}
	}
	return parseSize(def, def)
}

func ExecuteMerge(ctx context.Context, job *Job, req MergeRequest) (string, error) {
	if len(req.Paths) == 0 {
		return "", fmt.Errorf("no input videos")
	}
	outDir, err := resolveOutDir(req.OutDir, req.Paths[0])
	if err != nil {
		return "", err
	}
	req.Encode.Normalize()

	def := "1920x1080"
	if req.Mode == "vertical" {
		def = "1080x1920"
	}
	W, H := parseSize(req.Size, def)
	fps := req.Encode.FPS
	if fps == 0 {
		fps = 30
	}

	var probes []*ProbeResult
	var totalDuration float64
	for _, p := range req.Paths {
		pr, err := ProbeVideo(p)
		if err != nil {
			return "", fmt.Errorf("cannot read %s: %w", p, err)
		}
		probes = append(probes, pr)
		totalDuration += pr.Duration
	}

	var fc strings.Builder
	var inputs []string

	for i, p := range req.Paths {
		inputs = append(inputs, "-i", p)

		if req.Mode == "horizontal" {
			// fit inside the frame, pad with black bars, never distort
			fmt.Fprintf(&fc,
				"[%d:v]scale=%d:%d:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:black,setsar=1,fps=%d[v%d];",
				i, W, H, W, H, fps, i)
		} else {
			// centre-crop to the target aspect ratio, then scale: no bars, no distortion
			fmt.Fprintf(&fc,
				"[%d:v]crop='if(gte(a,%d/%d),ih*%d/%d,iw)':'if(gte(a,%d/%d),ih,iw*%d/%d)':'(iw-ow)/2':'(ih-oh)/2',scale=%d:%d,setsar=1,fps=%d[v%d];",
				i, W, H, W, H, W, H, H, W, W, H, fps, i)
		}

		if probes[i].HasAudio {
			fmt.Fprintf(&fc, "[%d:a]aformat=sample_rates=48000:channel_layouts=stereo[a%d];", i, i)
		} else {
			fmt.Fprintf(&fc, "anullsrc=r=48000:cl=stereo,atrim=duration=%.3f[a%d];", probes[i].Duration, i)
		}
	}
	for i := range req.Paths {
		fmt.Fprintf(&fc, "[v%d][a%d]", i, i)
	}
	fmt.Fprintf(&fc, "concat=n=%d:v=1:a=1[outv][outa]", len(req.Paths))

	outPath := uniquePath(outDir, "merged_"+req.Mode+"_"+time.Now().Format("20060102_150405"), ".mp4")

	args := []string{"-y"}
	args = append(args, inputs...)
	args = append(args, "-filter_complex", fc.String(), "-map", "[outv]", "-map", "[outa]")
	args = append(args, req.Encode.VideoArgs()...)
	args = append(args, req.Encode.AudioArgs()...)
	args = append(args, "-movflags", "+faststart", "-progress", "pipe:1", outPath)

	err = runFFmpegWithProgress(ctx, job, args, totalDuration, func(ratio float64) {
		job.UpdateProgress(ratio*100, "Merging and encoding")
	})
	if err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	return outPath, nil
}

func runFFmpegWithProgress(ctx context.Context, job *Job, args []string, duration float64, onProgress func(ratio float64)) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return err
	}
	job.SetProc(cmd.Process)
	defer job.ClearProc()

	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "out_time_us=") {
			us, err := strconv.ParseFloat(strings.TrimPrefix(line, "out_time_us="), 64)
			if err == nil && duration > 0 {
				ratio := us / 1e6 / duration
				if ratio > 1 {
					ratio = 1
				}
				if ratio < 0 {
					ratio = 0
				}
				onProgress(ratio)
			}
		}
	}

	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			lines := strings.Split(msg, "\n")
			if len(lines) > 8 {
				lines = lines[len(lines)-8:]
			}
			return fmt.Errorf("ffmpeg failed (%w): %s", err, strings.TrimSpace(strings.Join(lines, "\n")))
		}
		return err
	}
	return nil
}
