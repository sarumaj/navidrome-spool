// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

// onAlbum files a real Opus file of a song into the person's library, tagged as on the album
// (title, album artist, MusicBrainz release, date), with lyrics and the folder's cover, and its
// row.
func onAlbum(t *testing.T, v *env, person, path, title, album, release, date string) int64 {
	t.Helper()
	p, _ := v.e.Config.Person(person)
	full := filepath.Join(p.Library, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../tags/testdata/sine.opus")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, b, 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := tags.Read(full)
	c.Set("TITLE", title)
	c.Set("ARTIST", "Adele")
	c.Set("ALBUM", album)
	c.Set("ALBUMARTIST", "Adele")
	c.Set("MUSICBRAINZ_ALBUMID", release)
	c.Set("DATE", date)
	c.Set("METADATA_BLOCK_PICTURE", tags.Picture("image/jpeg", []byte("cover of "+release), 0, 0))
	if err := tags.Write(full, c); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(lyricsOf(full), []byte("lyrics of "+title), 0o600)
	_ = os.WriteFile(filepath.Join(filepath.Dir(full), "cover.jpg"), []byte("cover of "+release), 0o600)
	id, err := v.e.Store.AddKnown(context.Background(), "spotify", provider.Track{ID: person + path, Title: title,
		Artists: []string{"Adele"}, Album: album, AlbumArtists: []string{"Adele"}, ReleaseDate: date, Duration: time.Second}, person, path)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func keys(d AlbumDuplicates) (out []string) {
	for _, a := range d.Albums {
		out = append(out, a.Key)
	}
	return out
}

func TestAlbumsShownApartAreFound(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	onAlbum(t, v, "anna", "Adele/Adele - 25 (2015)/01 Hello.opus", "Hello", "25", "rel-a", "2015-11-20")
	onAlbum(t, v, "anna", "Adele/Adele - 25 (2015)/03 Send My Love.opus", "Send My Love", "25", "rel-a", "2015-11-20")
	onAlbum(t, v, "anna", "Adele/Adele - 25 (2015)/02 Remedy.opus", "Remedy", "25", "rel-b", "2015-11-20")
	onAlbum(t, v, "anna", "Adele/Adele - 21 (2011)/01 Rolling.opus", "Rolling in the Deep", "21", "rel-c", "2011")
	// The same release in another person's library is another album in Navidrome.
	onAlbum(t, v, "ben", "Adele/Adele - 25 (2015)/04 Water.opus", "Water Under the Bridge", "25", "rel-a", "2015-11-20")
	groups, err := v.e.FindAlbumDuplicates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || len(groups[0].Albums) != 3 || groups[0].Title != "25" || groups[0].Artist != "Adele" {
		t.Fatalf("groups %+v", groups)
	}
	a := groups[0].Albums
	if len(a[0].Songs) != 2 || a[0].MBID != "rel-a" || a[0].Library != "anna" ||
		!reflect.DeepEqual(a[0].Folders, []string{"Adele/Adele - 25 (2015)"}) {
		t.Errorf("the largest first: %+v", a[0])
	}
	if want := []string{"in different libraries", "different MusicBrainz releases"}; !reflect.DeepEqual(groups[0].Reasons, want) {
		t.Errorf("reasons %v, want %v", groups[0].Reasons, want)
	}
	// Without shared libraries each person's albums are their own: ben's is anna's album.
	no := false
	v.e.Config.Library.Shared = &no
	groups, _ = v.e.FindAlbumDuplicates(ctx)
	if len(groups) != 1 || len(groups[0].Albums) != 2 || len(groups[0].Albums[0].Songs) != 3 {
		t.Fatalf("not shared: %+v", groups)
	}
}

func TestMergeAlbumsMovesTheSongsIntoTheKeptAlbum(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Config.DataDir = t.TempDir()
	onAlbum(t, v, "anna", "Adele/Adele - 25 (2015)/01 Hello.opus", "Hello", "25", "rel-a", "2015-11-20")
	water := onAlbum(t, v, "ben", "Adele/Adele - 25 (2015)/04 Water.opus", "Water Under the Bridge", "25", "rel-b", "2015-11-21")
	_ = v.e.Store.SetPicks(ctx, "ben", "spotify", map[string]string{"mix": "Mix"})
	_ = v.e.Store.SetWants(ctx, "ben", "spotify", "mix", []int64{water})
	song, _ := v.e.Store.Song(ctx, water)
	song.NavidromeID = "nd-old"
	_ = v.e.Store.UpdateSong(ctx, song)
	groups, _ := v.e.FindAlbumDuplicates(ctx)
	if len(groups) != 1 {
		t.Fatalf("groups %+v", groups)
	}
	k := keys(groups[0])
	if err := v.e.MergeAlbums(ctx, k[0], k[1:]); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(v.anna.Library, "Adele/Adele - 25 (2015)/Adele - 25 (2015) - 01 - Water Under the Bridge.opus")
	c, err := tags.Read(moved)
	if err != nil {
		t.Fatalf("the moved song: %v", err)
	}
	if c.Get("MUSICBRAINZ_ALBUMID") != "rel-a" || c.Get("DATE") != "2015-11-20" || c.Get("TITLE") != "Water Under the Bridge" ||
		c.Get("METADATA_BLOCK_PICTURE") != tags.Picture("image/jpeg", []byte("cover of rel-a"), 0, 0) {
		t.Errorf("the moved song's tags %v", c)
	}
	if b, _ := os.ReadFile(lyricsOf(moved)); string(b) != "lyrics of Water Under the Bridge" {
		t.Errorf("its lyrics: %q", b)
	}
	song, _ = v.e.Store.Song(ctx, water)
	if song.Owner != "anna" || song.Path != "Adele/Adele - 25 (2015)/Adele - 25 (2015) - 01 - Water Under the Bridge.opus" ||
		song.NavidromeID != "" || song.Track.ReleaseDate != "2015-11-20" {
		t.Errorf("the song's row %+v", song)
	}
	// Ben's folder, songless now, is in the trash with its cover; anna's cover stays.
	benP, _ := v.e.Config.Person("ben")
	ben := filepath.Join(benP.Library, "Adele/Adele - 25 (2015)")
	if _, err := os.Stat(ben); !os.IsNotExist(err) {
		t.Errorf("ben's folder is still there: %v", err)
	}
	if trashed, _ := filepath.Glob(filepath.Join(v.e.Config.DataDir, "trash", "*", "ben", "Adele", "Adele - 25 (2015)", "cover.jpg")); len(trashed) != 1 {
		t.Errorf("ben's cover in the trash: %v", trashed)
	}
	if b, _ := os.ReadFile(filepath.Join(v.anna.Library, "Adele/Adele - 25 (2015)/cover.jpg")); string(b) != "cover of rel-a" {
		t.Errorf("anna's cover: %q", b)
	}
	if groups, _ := v.e.FindAlbumDuplicates(ctx); len(groups) != 0 {
		t.Errorf("still apart: %+v", groups)
	}
}

func TestMergeAlbumsKeepsBothSongsOfOneName(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Config.DataDir = t.TempDir()
	onAlbum(t, v, "anna", "Adele/Adele - 25 (2015)/Adele - 25 (2015) - 01 - Hello.opus", "Hello", "25", "rel-a", "2015")
	again := onAlbum(t, v, "anna", "Adele/Adele - 25 (2015) [b]/Hello.opus", "Hello", "25", "rel-b", "2015")
	groups, _ := v.e.FindAlbumDuplicates(ctx)
	k := keys(groups[0])
	keep := k[0]
	if groups[0].Albums[0].MBID != "rel-a" {
		keep = k[1]
	}
	drop := k[0]
	if drop == keep {
		drop = k[1]
	}
	if err := v.e.MergeAlbums(ctx, keep, []string{drop}); err != nil {
		t.Fatal(err)
	}
	song, _ := v.e.Store.Song(ctx, again)
	if song.Path != "Adele/Adele - 25 (2015)/Adele - 25 (2015) - 01 - Hello (2).opus" {
		t.Errorf("path %q: beside the other, not over it", song.Path)
	}
	// Both are now one song twice: the song duplicates find them.
	if d, _ := v.e.FindDuplicates(ctx); len(d) != 1 {
		t.Errorf("song duplicates %+v", d)
	}
}

func TestMergeAlbumsMakesEachPersonsCopyAnew(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Config.DataDir = t.TempDir()
	no := false
	v.e.Config.Library.Shared = &no
	onAlbum(t, v, "anna", "Adele/Adele - 25 (2015)/01 Hello.opus", "Hello", "25", "rel-a", "2015")
	remedy := onAlbum(t, v, "anna", "Adele/Adele - 25/02 Remedy.opus", "Remedy", "25", "rel-b", "2015")
	ben, _ := v.e.Config.Person("ben")
	old := filepath.Join(ben.Library, "Adele/Adele - 25/02 Remedy.opus")
	if err := place(filepath.Join(v.anna.Library, "Adele/Adele - 25/02 Remedy.opus"), old); err != nil {
		t.Fatal(err)
	}
	_ = v.e.Store.SaveCopy(ctx, store.Copy{Song: remedy, Person: "ben", Path: "Adele/Adele - 25/02 Remedy.opus", NavidromeID: "nd-ben"})
	groups, _ := v.e.FindAlbumDuplicates(ctx)
	var keep, drop string
	for _, a := range groups[0].Albums {
		if a.MBID == "rel-a" {
			keep = a.Key
		} else {
			drop = a.Key
		}
	}
	if err := v.e.MergeAlbums(ctx, keep, []string{drop}); err != nil {
		t.Fatal(err)
	}
	copies, _ := v.e.Store.Copies(ctx, remedy)
	cp := copies["ben"]
	if cp.Path != "Adele/Adele - 25 (2015)/Adele - 25 (2015) - 01 - Remedy.opus" || cp.NavidromeID != "" {
		t.Fatalf("ben's copy %+v", cp)
	}
	c, err := tags.Read(filepath.Join(ben.Library, cp.Path))
	if err != nil || c.Get("MUSICBRAINZ_ALBUMID") != "rel-a" {
		t.Errorf("ben's copy is not the retagged song: %v %v", c, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("ben's old copy is still there: %v", err)
	}
}

func TestMergeAlbumsRefusesAlbumsThatAreNotOneGroup(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Config.DataDir = t.TempDir()
	onAlbum(t, v, "anna", "Adele/A/01 Hello.opus", "Hello", "25", "rel-a", "2015")
	onAlbum(t, v, "anna", "Adele/B/02 Remedy.opus", "Remedy", "25", "rel-b", "2015")
	onAlbum(t, v, "anna", "Adele/C/01 Rolling.opus", "Rolling", "21", "rel-c", "2011")
	groups, _ := v.e.FindAlbumDuplicates(ctx)
	k := keys(groups[0])
	for _, tc := range []struct {
		keep string
		drop []string
	}{{k[0], nil}, {k[0], []string{k[0]}}, {k[0], []string{"0123456789abcdef"}}, {"nope", []string{k[1]}}} {
		if err := v.e.MergeAlbums(ctx, tc.keep, tc.drop); err == nil || !strings.Contains(err.Error(), "not one group") {
			t.Errorf("keep %s drop %v: %v", tc.keep, tc.drop, err)
		}
	}
	if _, err := os.Stat(filepath.Join(v.anna.Library, "Adele/B/02 Remedy.opus")); err != nil {
		t.Errorf("a refused merge moved a file: %v", err)
	}
}
