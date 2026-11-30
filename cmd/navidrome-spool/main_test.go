// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"testing"
)

func TestVersion(t *testing.T) {
	var out, errs bytes.Buffer
	if code := run([]string{"version"}, &out, &errs); code != 0 || out.String() != "dev\n" {
		t.Fatalf("version: code %d, output %q", code, out.String())
	}
}

func TestUsage(t *testing.T) {
	var out, errs bytes.Buffer
	if code := run(nil, &out, &errs); code != 2 || errs.Len() == 0 {
		t.Fatalf("no subcommand: code %d, stderr %q", code, errs.String())
	}
}
