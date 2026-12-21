// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// TestTheArtIsTheCommittedArt holds every drawing to the file in app/ui/art, byte for byte: those files were written
// by the original drawing program, so any change to the random numbers, the arithmetic or the formatting shows here.
func TestTheArtIsTheCommittedArt(t *testing.T) {
	for _, f := range files() {
		want, err := os.ReadFile(filepath.Join("..", "ui", "art", f[0]))
		if err != nil {
			t.Fatal(err)
		}
		if f[1] != string(want) {
			t.Errorf("%s differs from the committed file (%d bytes drawn, %d committed)", f[0], len(f[1]), len(want))
		}
	}
}

// TestTheIconIsTheOriginalIcon: the icon's SVG is not committed (src-tauri/icons/ is made from it), so its hash, from
// the original drawing program's output, stands in for it.
func TestTheIconIsTheOriginalIcon(t *testing.T) {
	sum := sha256.Sum256([]byte(appIcon()))
	if got := hex.EncodeToString(sum[:]); got != "ebfcbda39ab059508787442006a9453443df15446890c011a1e35928b110cd2b" {
		t.Errorf("icon hash %s", got)
	}
}

// TestTheGeneratorIsPythonsMersenneTwister pins the first draws of random.Random(5): seeding, the 53-bit float and
// the choice's rejection sampling.
func TestTheGeneratorIsPythonsMersenneTwister(t *testing.T) {
	r := newRNG(5)
	if got := r.random(); got != 0.6229016948897019 {
		t.Errorf("random() = %v", got)
	}
	if got := r.choice([]float64{0, 1, 2, 3, 4}); got != 2 {
		t.Errorf("choice = %v", got)
	}
}
