// Copyright © 2026 Meroxa, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package file

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests of the v2 committed-length marker (L, E, identity). Open cuts back to
// L only when it can prove the bytes past L are the unacknowledged batch in
// flight: the same file, and no more bytes than the batch could have written.

// A file that replaced the output between runs is not the file the length was
// recorded for: it is never cut, even when it is shorter than the batch end and
// a newline sits at L-1.
func TestDestination_OpenRefusesReplacedOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	d := openDest(ctx, t, path)
	writeAll(t, d, benchmarkRecord(1))
	l := readCommitted(t, path)
	crashMidBatch(t, d, strings.Repeat("x", 400)) // E = L + 400

	// Another file at the same path: complete lines past L, within E.
	other := readFile(t, path)[:l] + strings.Repeat("y", 99) + "\n"
	tmp := path + ".other"
	if err := os.WriteFile(tmp, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}

	d, err := openRaw(ctx, path, false)
	wantCoded(t, err, ErrCodeCommittedLengthMismatch, path)
	if got := readFile(t, path); got != other {
		t.Fatalf("Open changed a file it did not write: %d bytes, want %d", len(got), len(other))
	}
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
}

// Complete lines appended after a crash (an older version after a downgrade,
// or a second writer) lie past the end of the batch that was in flight. They
// may be acknowledged data, so Open refuses instead of cutting them.
func TestDestination_OpenRefusesBytesPastBatchEnd(t *testing.T) {
	for name, crashed := range map[string]bool{"after a crash mid-batch": true, "after a clean batch": false} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.jsonl")
			ctx := context.Background()
			d := openDest(ctx, t, path)
			writeAll(t, d, benchmarkRecord(1))
			if crashed {
				crashMidBatch(t, d, `{"torn`)
			} else {
				kill(d)
			}
			appendBytes(t, path, string(benchmarkRecord(7).Bytes())+"\n"+string(benchmarkRecord(8).Bytes())+"\n")
			want := readFile(t, path)
			wantMarker := readMarker(t, path)

			d, err := openRaw(ctx, path, false)
			wantCoded(t, err, ErrCodeCommittedLengthMismatch, path)
			if got := readFile(t, path); got != want {
				t.Fatalf("Open removed bytes it could not prove it wrote: %d bytes, want %d", len(got), len(want))
			}
			if got := readMarker(t, path); got != wantMarker {
				t.Fatalf("Open changed the marker: %+v, want %+v", got, wantMarker)
			}
			if err := d.Teardown(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A crash in the middle of a batch with a v2 marker loses nothing: Open cuts to
// L, the batch is delivered again, and every acknowledged record is kept.
func TestDestination_CrashMidBatchV2LosesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	d := openDest(ctx, t, path)
	writeAll(t, d, benchmarkRecord(1), benchmarkRecord(2))
	batch3 := string(benchmarkRecord(3).Bytes()) + "\n"
	crashMidBatch(t, d, batch3[:len(batch3)/2]) // half of the unacknowledged batch

	d, err := openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	writeAll(t, d, benchmarkRecord(3)) // redelivery
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2), benchmarkRecord(3))
}

// Upgrade: an output written by v0.13.0 has a legacy 8-byte marker. With the
// output exactly L bytes long Open keeps it whole and rewrites the marker as v2.
func TestDestination_OpenLegacyMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	d := openDest(ctx, t, path)
	writeAll(t, d, benchmarkRecord(1), benchmarkRecord(2))
	kill(d)
	l := readCommitted(t, path)
	setCommitted(t, path, uint64(l)) //nolint:gosec // test

	d, err := openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if m := readMarker(t, path); m.Length != l || m.End != l || m.ID == (fileIdent{}) {
		t.Fatalf("marker after Open = %+v, want a v2 marker (L=E=%d) with the output's identity", m, l)
	}
	writeAll(t, d, benchmarkRecord(3))
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2), benchmarkRecord(3))
}

// A legacy marker cannot say whether bytes past L are a batch that was never
// acknowledged or records appended since: Open refuses unless the operator
// opts in.
func TestDestination_OpenLegacyMarkerWithTail(t *testing.T) {
	for name, tail := range map[string]string{
		"torn tail":      `{"torn`,
		"complete lines": string(benchmarkRecord(7).Bytes()) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.jsonl")
			ctx := context.Background()
			d := openDest(ctx, t, path)
			writeAll(t, d, benchmarkRecord(1))
			kill(d)
			l := readCommitted(t, path)
			setCommitted(t, path, uint64(l)) //nolint:gosec // test
			appendBytes(t, path, tail)
			full := readFile(t, path)

			d, err := openRaw(ctx, path, false)
			wantCoded(t, err, ErrCodeCommittedLengthMismatch, path)
			if got := readFile(t, path); got != full {
				t.Fatalf("Open changed the output: %q", got)
			}
			if got := readCommitted(t, path); got != l || len(readFileBytes(t, committedPath(path))) != committedSize {
				t.Fatalf("Open changed the legacy marker")
			}
			_ = d.Teardown(ctx)

			// The opt-in cuts back to L and moves to a v2 marker.
			ctx2, logs := logCtx()
			d, err = openRaw(ctx2, path, true)
			if err != nil {
				t.Fatalf("Open with allowTruncateUncommitted: %v", err)
			}
			if got := readFile(t, path); got != full[:l] {
				t.Fatalf("output = %q, want it cut to %d bytes", got, l)
			}
			if m := readMarker(t, path); m.Length != l || m.End != l {
				t.Fatalf("marker = %+v", m)
			}
			if w := warnings(t, logs); len(w) != 1 || w[0]["allowTruncateUncommitted"] != true {
				t.Fatalf("warnings = %v, want one naming allowTruncateUncommitted", w)
			}
			if err := d.Teardown(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Downgrade and upgrade again: after a clean stop the marker is empty, so an
// older version appends freely and this version keeps everything.
func TestDestination_DowngradeAfterCleanStop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	d := openDest(ctx, t, path)
	writeAll(t, d, benchmarkRecord(1))
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	appendBytes(t, path, string(benchmarkRecord(2).Bytes())+"\n") // v0.12.0 appends
	d, err := openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2))
}

// A 40-byte file that is not a v2 marker, and a v2 marker whose E is below L,
// are invalid, not guessed at.
func TestDestination_OpenRefusesInvalidV2Marker(t *testing.T) {
	good := make([]byte, committedSizeV2)
	copy(good, committedMagic)
	badE := append([]byte(nil), good...)
	binary.BigEndian.PutUint64(badE[8:], 10)
	binary.BigEndian.PutUint64(badE[16:], 5)
	for name, content := range map[string][]byte{
		"zeros":   make([]byte, committedSizeV2),
		"E below": badE,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.jsonl")
			if err := os.WriteFile(path, []byte("{\"a\":1}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(committedPath(path), content, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := openRaw(context.Background(), path, false)
			wantCoded(t, err, ErrCodeCommittedLengthInvalid, path)
		})
	}
}

// The destination holds an exclusive lock on its output while it is open: a
// second destination on the same path refuses, changes nothing, and works once
// the first is torn down.
func TestDestination_SecondDestinationOnSamePathIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	first := openDest(ctx, t, path)
	writeAll(t, first, benchmarkRecord(1))
	want := readFile(t, path)
	marker := readMarker(t, path)

	second, err := openRaw(ctx, path, false)
	wantCoded(t, err, ErrCodeOutputLocked, path)
	if got := readFile(t, path); got != want {
		t.Fatalf("the refused Open changed the output")
	}
	if got := readMarker(t, path); got != marker {
		t.Fatalf("the refused Open changed the marker: %+v, want %+v", got, marker)
	}
	if err := second.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	writeAll(t, first, benchmarkRecord(2)) // the holder is unaffected

	if err := first.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	second, err = openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open after the holder stopped: %v", err)
	}
	if err := second.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2))
}

// The identity is the inode: the device number changes when a volume is
// remounted (overlay, NFS, a moved volume), so a marker recorded under another
// device number still matches the same file, and another inode never does
// (TestDestination_OpenRefusesReplacedOutput).
func TestDestination_OpenAcceptsSameInodeOtherDevice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	d := openDest(ctx, t, path)
	writeAll(t, d, benchmarkRecord(1))
	torn := `{"torn`
	crashMidBatch(t, d, torn)

	m := readMarker(t, path)
	m.ID.Dev++ // the volume came back under another device number
	c, err := os.OpenFile(committedPath(path), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeCommitted(c, m); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	d, err = openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open after a remount: %v", err)
	}
	writeAll(t, d, benchmarkRecord(2))
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2))
}
