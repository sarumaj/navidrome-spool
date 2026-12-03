// SPDX-License-Identifier: GPL-3.0-or-later

// Package tags reads and writes the tags of Ogg Opus files: the Vorbis comments of the
// OpusTags packet, with the cover art as METADATA_BLOCK_PICTURE. Pure Go: a cover is too large
// for ffmpeg's command line, and rewriting the one packet leaves the audio untouched.
//
// An Ogg Opus stream starts with the OpusHead packet on a page of its own and the OpusTags
// packet on the next page(s), which it ends; the audio starts on a fresh page (RFC 7845, 5).
// Writing replaces the OpusTags pages, renumbers the pages after them and recomputes their
// checksums.
package tags

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Comments are Vorbis comments: upper-case field names, each with one or more values.
type Comments map[string][]string

// Set replaces a field's values; no values removes it.
func (c Comments) Set(field string, values ...string) {
	field = strings.ToUpper(field)
	var kept []string
	for _, v := range values {
		if v != "" {
			kept = append(kept, v)
		}
	}
	if len(kept) == 0 {
		delete(c, field)
		return
	}
	c[field] = kept
}

// Get returns a field's first value.
func (c Comments) Get(field string) string {
	if v := c[strings.ToUpper(field)]; len(v) > 0 {
		return v[0]
	}
	return ""
}

type page struct {
	headerType byte
	granule    uint64
	serial     uint32
	sequence   uint32
	segments   []byte
	data       []byte
}

var errNotOpus = errors.New("not an Ogg Opus file")

func parsePages(b []byte) ([]page, error) {
	var pages []page
	for len(b) > 0 {
		if len(b) < 27 || string(b[:4]) != "OggS" || b[4] != 0 {
			return nil, errNotOpus
		}
		n := int(b[26])
		if len(b) < 27+n {
			return nil, errNotOpus
		}
		segs := b[27 : 27+n]
		size := 0
		for _, s := range segs {
			size += int(s)
		}
		if len(b) < 27+n+size {
			return nil, errors.New("the Ogg file is cut short")
		}
		pages = append(pages, page{
			headerType: b[5], granule: binary.LittleEndian.Uint64(b[6:14]), serial: binary.LittleEndian.Uint32(b[14:18]),
			sequence: binary.LittleEndian.Uint32(b[18:22]), segments: segs, data: b[27+n : 27+n+size],
		})
		b = b[27+n+size:]
	}
	return pages, nil
}

var crcTable = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for range 8 {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

func (p page) bytes() []byte {
	out := make([]byte, 27, 27+len(p.segments)+len(p.data))
	copy(out, "OggS")
	out[5] = p.headerType
	binary.LittleEndian.PutUint64(out[6:], p.granule)
	binary.LittleEndian.PutUint32(out[14:], p.serial)
	binary.LittleEndian.PutUint32(out[18:], p.sequence)
	out[26] = byte(len(p.segments))
	out = append(out, p.segments...)
	out = append(out, p.data...)
	var crc uint32
	for _, c := range out {
		crc = crc<<8 ^ crcTable[byte(crc>>24)^c]
	}
	binary.LittleEndian.PutUint32(out[22:], crc)
	return out
}

// split reads the head packet, the tags packet and the index of the first audio page.
func split(pages []page) (head, tagsPacket []byte, audio int, err error) {
	if len(pages) < 2 || !bytes.HasPrefix(pages[0].data, []byte("OpusHead")) {
		return nil, nil, 0, errNotOpus
	}
	for i := 1; i < len(pages); i++ {
		tagsPacket = append(tagsPacket, pages[i].data...)
		segs := pages[i].segments
		if len(segs) > 0 && segs[len(segs)-1] < 255 {
			if !bytes.HasPrefix(tagsPacket, []byte("OpusTags")) {
				return nil, nil, 0, errNotOpus
			}
			// The tags packet must end its page; anything after it on the page is not allowed.
			end := 0
			for _, s := range segs {
				end += int(s)
				if s < 255 {
					break
				}
			}
			if end != len(pages[i].data) {
				return nil, nil, 0, errors.New("the OpusTags packet does not end its page")
			}
			return pages[0].data, tagsPacket, i + 1, nil
		}
	}
	return nil, nil, 0, errNotOpus
}

func parseComments(packet []byte) (vendor string, c Comments, err error) {
	c = Comments{}
	r := packet[8:]
	read := func() (string, bool) {
		if len(r) < 4 {
			return "", false
		}
		n := binary.LittleEndian.Uint32(r)
		if uint64(len(r)-4) < uint64(n) {
			return "", false
		}
		s := string(r[4 : 4+n])
		r = r[4+n:]
		return s, true
	}
	vendor, ok := read()
	if !ok || len(r) < 4 {
		return "", nil, errors.New("broken OpusTags")
	}
	count := binary.LittleEndian.Uint32(r)
	r = r[4:]
	for range count {
		s, ok := read()
		if !ok {
			return "", nil, errors.New("broken OpusTags")
		}
		if k, v, found := strings.Cut(s, "="); found {
			k = strings.ToUpper(k)
			c[k] = append(c[k], v)
		}
	}
	return vendor, c, nil
}

func buildComments(vendor string, c Comments) []byte {
	var b bytes.Buffer
	b.WriteString("OpusTags")
	put := func(s string) {
		_ = binary.Write(&b, binary.LittleEndian, uint32(len(s)))
		b.WriteString(s)
	}
	put(vendor)
	keys := make([]string, 0, len(c))
	n := 0
	for k, vs := range c {
		keys = append(keys, k)
		n += len(vs)
	}
	sort.Strings(keys)
	_ = binary.Write(&b, binary.LittleEndian, uint32(n))
	for _, k := range keys {
		for _, v := range c[k] {
			put(k + "=" + v)
		}
	}
	return b.Bytes()
}

// paginate lays a header packet out on pages: 255 segments of 255 bytes at most each.
func paginate(packet []byte, serial, firstSeq uint32) []page {
	var lacing []byte
	for n := len(packet); ; n -= 255 {
		if n < 255 {
			lacing = append(lacing, byte(n))
			break
		}
		lacing = append(lacing, 255)
	}
	var pages []page
	offset := 0
	for i := 0; len(lacing) > 0; i++ {
		segs := lacing[:min(255, len(lacing))]
		lacing = lacing[len(segs):]
		size := 0
		for _, s := range segs {
			size += int(s)
		}
		p := page{serial: serial, sequence: firstSeq + uint32(i), segments: segs, data: packet[offset : offset+size]}
		if i > 0 {
			p.headerType = 1 // continues the packet of the page before
		}
		offset += size
		pages = append(pages, p)
	}
	return pages
}

// Read returns a file's comments.
func Read(path string) (Comments, error) {
	b, err := os.ReadFile(path) //nolint:gosec // a file of the library
	if err != nil {
		return nil, err
	}
	pages, err := parsePages(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	_, packet, _, err := split(pages)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	_, c, err := parseComments(packet)
	return c, err
}

// ReadHead returns a file's comments like Read, reading only the pages before the audio: for
// many files at a time, where reading each whole file would be slow.
func ReadHead(path string) (Comments, error) {
	f, err := os.Open(path) //nolint:gosec // a file of the library
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 64<<10)
	var pages []page
	size := 0
	for {
		p, err := readPage(r)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		pages = append(pages, p)
		if len(pages) == 1 && !bytes.HasPrefix(p.data, []byte("OpusHead")) {
			return nil, fmt.Errorf("%s: %w", path, errNotOpus)
		}
		if size += len(p.data); size > maxTags {
			return nil, fmt.Errorf("%s: the tags are larger than %d bytes", path, maxTags)
		}
		// The tags packet ends on the first page after the head whose last segment is short.
		if segs := p.segments; len(pages) > 1 && len(segs) > 0 && segs[len(segs)-1] < 255 {
			_, packet, _, err := split(pages)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			_, c, err := parseComments(packet)
			return c, err
		}
	}
}

// maxTags is the most ReadHead reads of a file's head and tags: a large cover is a few MB.
const maxTags = 32 << 20

// readPage reads one Ogg page.
func readPage(r io.Reader) (page, error) {
	var h [27]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return page{}, errors.New("the Ogg file is cut short")
		}
		return page{}, err
	}
	if string(h[:4]) != "OggS" || h[4] != 0 {
		return page{}, errNotOpus
	}
	segs := make([]byte, h[26])
	if _, err := io.ReadFull(r, segs); err != nil {
		return page{}, errors.New("the Ogg file is cut short")
	}
	size := 0
	for _, s := range segs {
		size += int(s)
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return page{}, errors.New("the Ogg file is cut short")
	}
	return page{headerType: h[5], granule: binary.LittleEndian.Uint64(h[6:14]), serial: binary.LittleEndian.Uint32(h[14:18]),
		sequence: binary.LittleEndian.Uint32(h[18:22]), segments: segs, data: data}, nil
}

// Write replaces a file's comments (the vendor string is kept), through a new file renamed
// over the old one, so that a crash leaves one or the other.
func Write(path string, c Comments) error {
	b, err := os.ReadFile(path) //nolint:gosec // a file of the library
	if err != nil {
		return err
	}
	pages, err := parsePages(b)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	_, packet, audio, err := split(pages)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	vendor, _, err := parseComments(packet)
	if err != nil {
		return err
	}
	serial := pages[0].serial
	var out bytes.Buffer
	out.Write(pages[0].bytes())
	tagPages := paginate(buildComments(vendor, c), serial, 1)
	for _, p := range tagPages {
		out.Write(p.bytes())
	}
	seq := uint32(1 + len(tagPages))
	for _, p := range pages[audio:] {
		if p.serial == serial {
			p.sequence = seq
			seq++
		}
		out.Write(p.bytes())
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tags-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(out.Bytes()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if info, err := os.Stat(path); err == nil {
		_ = os.Chmod(tmp.Name(), info.Mode().Perm())
	}
	return os.Rename(tmp.Name(), path)
}

// Picture is the value of METADATA_BLOCK_PICTURE for a front cover: a FLAC picture block,
// base64.
func Picture(mime string, data []byte, width, height int) string {
	var b bytes.Buffer
	w := func(v uint32) { _ = binary.Write(&b, binary.BigEndian, v) }
	w(3) // front cover
	w(uint32(len(mime)))
	b.WriteString(mime)
	w(0) // no description
	w(uint32(width))
	w(uint32(height))
	w(24)
	w(0)
	w(uint32(len(data)))
	b.Write(data)
	return base64.StdEncoding.EncodeToString(b.Bytes())
}
