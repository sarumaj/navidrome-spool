// SPDX-License-Identifier: GPL-3.0-or-later

package secret

import (
	"bytes"
	"testing"
)

const key = "0123456789abcdef0123456789abcdef"

func TestSealOpen(t *testing.T) {
	box, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal([]byte("token"), "spotify/anna")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("token")) {
		t.Error("sealed value holds the plain text")
	}
	if plain, err := box.Open(sealed, "spotify/anna"); err != nil || string(plain) != "token" {
		t.Errorf("open: %q %v", plain, err)
	}
	if _, err := box.Open(sealed, "spotify/ben"); err == nil {
		t.Error("anna's token opened as ben's")
	}
	other, _ := New(key + "x")
	if _, err := other.Open(sealed, "spotify/anna"); err == nil {
		t.Error("opened with another secret")
	}
	if _, err := box.Open([]byte("x"), "spotify/anna"); err == nil {
		t.Error("opened a short value")
	}
}

func TestShortSecret(t *testing.T) {
	if _, err := New("short"); err == nil {
		t.Error("a short secret was accepted")
	}
}
