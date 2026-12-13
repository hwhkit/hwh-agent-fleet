package adapters

import (
	"strings"
	"testing"
)

func TestReadLinesSkipsOversized(t *testing.T) {
	huge := strings.Repeat("x", 200<<10) // larger than the 64 KiB read buffer
	in := "first\r\n" + huge + "\nsecond\n" + strings.Repeat("y", 100) + "\nlast"
	var got []string
	var skipped []int
	err := ReadLines(strings.NewReader(in), 150<<10, func(b []byte) { got = append(got, string(b)) },
		func(n int) { skipped = append(skipped, n) })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"first", "second", strings.Repeat("y", 100), "last"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines: %q", got)
	}
	if len(skipped) != 1 || skipped[0] != len(huge)+1 {
		t.Fatalf("skipped: %v", skipped)
	}
	// Long lines under the limit are reassembled across buffer refills.
	got = nil
	if err := ReadLines(strings.NewReader(huge+"\nz\n"), 1<<20, func(b []byte) { got = append(got, string(b)) }, nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != huge || got[1] != "z" {
		t.Fatalf("long line: %d lines", len(got))
	}
}
