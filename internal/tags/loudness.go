// SPDX-License-Identifier: GPL-3.0-or-later

package tags

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

// Loudness is a song's integrated loudness (LUFS) and true peak (dBTP), as ffmpeg's ebur128
// filter measures them.
type Loudness struct {
	Integrated float64
	Peak       float64
}

var (
	integrated = regexp.MustCompile(`(?s)Integrated loudness:.*?I:\s+(-?[0-9.]+) LUFS`)
	truePeak   = regexp.MustCompile(`(?s)True peak:.*?Peak:\s+(-?[0-9.]+|-inf) dBFS`)
)

// Measure runs ffmpeg (its path) over the file.
func Measure(ctx context.Context, ffmpeg, path string) (Loudness, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-nostats", "-i", path, //nolint:gosec // fixed arguments
		"-af", "ebur128=peak=true:framelog=quiet", "-f", "null", "-")
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return Loudness{}, fmt.Errorf("ffmpeg: %w", err)
	}
	return parseLoudness(out.String())
}

func parseLoudness(s string) (Loudness, error) {
	m := integrated.FindStringSubmatch(s)
	if m == nil {
		return Loudness{}, fmt.Errorf("ffmpeg measured no loudness")
	}
	l := Loudness{Peak: -70}
	l.Integrated, _ = strconv.ParseFloat(m[1], 64)
	if p := truePeak.FindStringSubmatch(s); p != nil && p[1] != "-inf" {
		l.Peak, _ = strconv.ParseFloat(p[1], 64)
	}
	return l, nil
}

// SetReplayGain writes the track's gain for ReplayGain 2.0's reference (-18 LUFS) and its peak,
// which Navidrome and most players read, and Opus's own R128_TRACK_GAIN (relative to -23 LUFS,
// in 1/256 dB), which Opus decoders read.
func (c Comments) SetReplayGain(l Loudness) {
	gain := -18 - l.Integrated
	c.Set("REPLAYGAIN_TRACK_GAIN", fmt.Sprintf("%.2f dB", gain))
	c.Set("REPLAYGAIN_TRACK_PEAK", fmt.Sprintf("%.6f", math.Pow(10, l.Peak/20)))
	c.Set("R128_TRACK_GAIN", strconv.Itoa(int(min(32767, max(-32768, (-23-l.Integrated)*256)))))
}
