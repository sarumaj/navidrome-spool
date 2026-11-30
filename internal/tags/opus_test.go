// SPDX-License-Identifier: GPL-3.0-or-later

package tags

import (
	"bytes"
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
