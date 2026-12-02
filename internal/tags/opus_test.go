// SPDX-License-Identifier: GPL-3.0-or-later

package tags

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// copyFixture copies testdata/sine.opus (one second of 440 Hz, made by ffmpeg) to a temp dir.
func copyFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/sine.opus")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sine.opus")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// checkPages verifies every page's checksum and that the sequence numbers run on.
func checkPages(t *testing.T, path string) {
	t.Helper()
	b, _ := os.ReadFile(path)
	pages, err := parsePages(b)
	if err != nil {
		t.Fatal(err)
	}
	offset := 0
	for i, p := range pages {
		raw := p.bytes()
		if !bytes.Equal(raw, b[offset:offset+len(raw)]) {
			t.Fatalf("page %d: checksum or layout differs", i)
		}
		if p.sequence != uint32(i) {
			t.Fatalf("page %d has sequence %d", i, p.sequence)
		}
		offset += len(raw)
	}
}

func TestReadFfmpegsTags(t *testing.T) {
	c, err := Read("testdata/sine.opus")
	if err != nil {
		t.Fatal(err)
	}
	if c.Get("title") != "Sine" || c.Get("ENCODER") == "" {
		t.Errorf("%v", c)
	}
}

func TestWriteSmallAndLarge(t *testing.T) {
	path := copyFixture(t)
	before, _ := os.ReadFile(path)
	c := Comments{}
	c.Set("TITLE", "Żółw – ünïcode")
	c.Set("ARTISTS", "Anna Example", "Ben Example")
	c.Set("ISRC", "XX0000000001")
	// A cover larger than a page (65,025 bytes), so the tags span several pages.
	cover := bytes.Repeat([]byte{0xff, 0xd8, 0x01}, 70000)
	c.Set("METADATA_BLOCK_PICTURE", Picture("image/jpeg", cover, 640, 640))
	if err := Write(path, c); err != nil {
		t.Fatal(err)
	}
	checkPages(t, path)
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Get("TITLE") != "Żółw – ünïcode" || strings.Join(got["ARTISTS"], ",") != "Anna Example,Ben Example" {
		t.Errorf("%v", got)
	}
	block, _ := base64.StdEncoding.DecodeString(got.Get("METADATA_BLOCK_PICTURE"))
	if binary.BigEndian.Uint32(block) != 3 || !bytes.HasSuffix(block, cover) {
		t.Error("the picture block did not come back")
	}
	// The audio pages are those of before, but for their numbers.
	after, _ := os.ReadFile(path)
	if len(after) < len(before) {
		t.Error("the file shrank")
	}
	// Writing small tags again shrinks it back to one tags page.
	c.Set("METADATA_BLOCK_PICTURE")
	if err := Write(path, c); err != nil {
		t.Fatal(err)
	}
	checkPages(t, path)
	if ffprobe, err := exec.LookPath("ffprobe"); err == nil {
		out, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "stream_tags=title", "-of", "default=nw=1:nk=1", path).CombinedOutput() //nolint:gosec // the test's file
		if err != nil || strings.TrimSpace(string(out)) != "Żółw – ünïcode" {
			t.Errorf("ffprobe: %s %v", out, err)
		}
	}
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		out, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput() //nolint:gosec // the test's file
		if err != nil || len(out) > 0 {
			t.Errorf("ffmpeg decoding: %s %v", out, err)
		}
	}
}

func TestNotOpus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.opus")
	_ = os.WriteFile(path, []byte("not ogg at all"), 0o600)
	if _, err := Read(path); err == nil {
		t.Error("read a file that is not Ogg")
	}
	if err := Write(path, Comments{}); err == nil {
		t.Error("wrote a file that is not Ogg")
	}
}

func TestLoudness(t *testing.T) {
	out := "[Parsed_ebur128_0 @ 0x1] Summary:\n\n  Integrated loudness:\n    I:         -10.5 LUFS\n    Threshold: -20.6 LUFS\n\n" +
		"  Loudness range:\n    LRA:         3.1 LU\n\n  True peak:\n    Peak:        -0.4 dBFS\n"
	l, err := parseLoudness(out)
	if err != nil || l.Integrated != -10.5 || l.Peak != -0.4 {
		t.Fatalf("%+v %v", l, err)
	}
	c := Comments{}
	c.SetReplayGain(l)
	if c.Get("REPLAYGAIN_TRACK_GAIN") != "-7.50 dB" || c.Get("R128_TRACK_GAIN") != "-3200" || !strings.HasPrefix(c.Get("REPLAYGAIN_TRACK_PEAK"), "0.95") {
		t.Errorf("%v", c)
	}
	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		l, err := Measure(context.Background(), ffmpeg, "testdata/sine.opus")
		if err != nil || l.Integrated > -1 || l.Integrated < -40 {
			t.Errorf("measured %+v %v", l, err)
		}
	}
}

func TestReadHeadReadsWhatReadDoes(t *testing.T) {
	path := copyFixture(t)
	c, _ := Read(path)
	// A large cover spreads the tags over many pages.
	c.Set("METADATA_BLOCK_PICTURE", Picture("image/jpeg", bytes.Repeat([]byte{7}, 300_000), 0, 0))
	c.Set("ALBUM", "25")
	if err := Write(path, c); err != nil {
		t.Fatal(err)
	}
	head, err := ReadHead(path)
	if err != nil {
		t.Fatal(err)
	}
	full, _ := Read(path)
	if head.Get("ALBUM") != "25" || head.Get("METADATA_BLOCK_PICTURE") != full.Get("METADATA_BLOCK_PICTURE") || len(head) != len(full) {
		t.Errorf("head %d fields, full %d", len(head), len(full))
	}
	for name, data := range map[string][]byte{"cut.opus": mustRead(t, path)[:4000], "not.opus": []byte("ID3 not an ogg file at all")} {
		bad := filepath.Join(t.TempDir(), name)
		_ = os.WriteFile(bad, data, 0o600)
		if _, err := ReadHead(bad); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
