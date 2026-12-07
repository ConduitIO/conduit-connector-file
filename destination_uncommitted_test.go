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
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/conduitio/conduit-commons/opencdc"
)

// Regression tests for ConduitIO/conduit-connector-file#139: Open used to cut
// an existing output back to its last newline when no committed length was
// recorded, which empties a binary file and shortens a text file that does not
// end with a newline. These tests fail on v0.13.0 because Open cuts the file.

func wantCoded(t *testing.T, err error, code, path string) {
	t.Helper()
	var ce *CodedError
	if !errors.As(err, &ce) || ce.Code != code || ce.Path != path {
		t.Fatalf("Open = %v, want %s for %q", err, code, path)
	}
	if !strings.Contains(err.Error(), "Fix:") {
		t.Fatalf("error has no fix: %v", err)
	}
}

func openRaw(ctx context.Context, path string, allow bool) (*Destination, error) {
	d := &Destination{config: DestinationConfig{Config: Config{Path: path}, AllowTruncateUncommitted: allow}}
	return d, d.Open(ctx)
}

// A non-empty output with no committed-length file is not one the destination
// can prove it wrote: Open refuses it, leaves every byte as it was, and leaves
// no committed-length file behind (an empty one reads as "stopped cleanly" and
// would let the next Open cut the file).
func TestDestination_OpenRefusesUncommittedOutput(t *testing.T) {
	cases := map[string]string{
		"binary, no newline":                  "\x00\x01\x02binary",
		"binary with a newline inside":        "\x89PNG\r\n\x1a\n\x00\x00\x00binary tail",
		"text without a trailing newline":     "line one\nline two\nlast line, no newline",
		"only a partial line":                 `{"c"`,
		"text with a trailing newline":        "line one\nline two\n",
		"complete records, trailing newline":  string(benchmarkRecord(1).Bytes()) + "\n",
		"larger than the backwards scan step": "a\n" + strings.Repeat("x", 3*64*1024+7),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.dat")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			// Twice: the second Open must refuse too, not find a marker the
			// first one left.
			for i := range 2 {
				d, err := openRaw(context.Background(), path, false)
				wantCoded(t, err, ErrCodeOutputUncommitted, path)
				if !strings.Contains(err.Error(), path) {
					t.Fatalf("attempt %d: error does not name the path: %v", i, err)
				}
				if got := readFile(t, path); got != content {
					t.Fatalf("attempt %d: Open changed the output: %d bytes, want %d", i, len(got), len(content))
				}
				if _, statErr := os.Lstat(committedPath(path)); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("attempt %d: Open left %s behind (%v)", i, committedPath(path), statErr)
				}
				if err := d.Teardown(context.Background()); err != nil {
					t.Fatalf("Teardown after a refused Open: %v", err)
				}
			}
		})
	}
}

// An empty output, and one that does not exist yet, are the destination's to
// create: nothing can be lost.
func TestDestination_OpenAcceptsEmptyOrNewOutput(t *testing.T) {
	for name, create := range map[string]bool{"empty file": true, "new file": false} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.jsonl")
			if create {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			d, err := openRaw(ctx, path, false)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			writeAll(t, d, benchmarkRecord(1))
			if err := d.Teardown(ctx); err != nil {
				t.Fatal(err)
			}
			assertWholeRecords(t, path, benchmarkRecord(1))
		})
	}
}

// With a valid committed length, cutting back to it is the crash recovery and
// needs no setting, whatever the torn tail holds (a binary fragment, no
// newline, a newline inside).
func TestDestination_OpenCutsToValidCommittedLengthWithoutOptIn(t *testing.T) {
	for name, tail := range map[string]string{
		"binary fragment":   "\x00\x01\x02\xff",
		"no newline":        `{"posi`,
		"newline in a tear": "{\"a\":\n{\"b",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.jsonl")
			ctx, logs := logCtx()
			d := openDest(ctx, t, path)
			writeAll(t, d, benchmarkRecord(1))
			kill(d)
			appendBytes(t, path, tail)

			d, err := openRaw(ctx, path, false)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			writeAll(t, d, benchmarkRecord(2))
			if err := d.Teardown(ctx); err != nil {
				t.Fatal(err)
			}
			assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2))
			if w := warnings(t, logs); len(w) != 1 || w[0]["bytesRemoved"] != float64(len(tail)) {
				t.Fatalf("warnings = %v, want one removing %d bytes", w, len(tail))
			}
		})
	}
}

// A crash right after the first Open (nothing written yet) leaves a recorded
// length of 0: the output is the destination's own and empty. A crash after a
// failed Write keeps the length too. Neither needs a setting, and neither
// loses an acknowledged byte.
func TestDestination_RestartAfterCrashNeedsNoOptIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()

	kill(openDest(ctx, t, path)) // crash before the first write
	d, err := openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open after a crash before the first write: %v", err)
	}
	writeAll(t, d, benchmarkRecord(1))
	kill(d) // crash after an acknowledged batch
	appendBytes(t, path, `{"torn`)

	d, err = openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open after a crash mid-batch: %v", err)
	}
	writeAll(t, d, benchmarkRecord(2))
	if err := d.Teardown(ctx); err != nil { // clean stop: committed length emptied
		t.Fatal(err)
	}
	// And a restart after the clean stop: the output ends with a newline and
	// its committed-length file is empty, so it is opened and kept whole.
	d, err = openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open after a clean stop: %v", err)
	}
	writeAll(t, d, benchmarkRecord(3))
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2), benchmarkRecord(3))
}

// An empty committed-length file (a clean stop, or one the user made) next to
// an output that does not end with a newline: the destination cannot prove
// where its last record ends, so it refuses instead of cutting.
func TestDestination_OpenRefusesUnterminatedTail(t *testing.T) {
	cases := map[string]string{
		"binary":                      "\x00\x01\x02binary",
		"text without final newline":  "line one\nline two\nlast",
		"only a partial line":         `{"c"`,
		"records then a partial line": string(benchmarkRecord(1).Bytes()) + "\n" + `{"posi`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.dat")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(committedPath(path), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			d, err := openRaw(context.Background(), path, false)
			wantCoded(t, err, ErrCodeOutputTailUnterminated, path)
			if got := readFile(t, path); got != content {
				t.Fatalf("Open changed the output: %q", got)
			}
			if err := d.Teardown(context.Background()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// An empty committed-length file the user made next to a file that ends with a
// newline is the documented upgrade path for an output of v0.12.0: it opens,
// and nothing is cut.
func TestDestination_OpenAcceptsEmptyCommittedFileOnCleanOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	content := string(benchmarkRecord(1).Bytes()) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(committedPath(path), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, err := openRaw(ctx, path, false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	writeAll(t, d, benchmarkRecord(2))
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2))
}

// allowTruncateUncommitted is the loud opt-in: it adopts an output with no
// committed length, and cuts what follows its last newline (all of a file with
// no newline). The warning says so.
func TestDestination_AllowTruncateUncommitted(t *testing.T) {
	cases := map[string]struct{ content, keep string }{
		"binary, no newline": {"\x00\x01\x02binary", ""},
		"partial last line":  {"a\nb\npartial", "a\nb\n"},
		"clean text":         {"a\nb\n", "a\nb\n"},
	}
	for name, tc := range cases {
		for _, committedFile := range []string{"missing", "empty"} {
			t.Run(name+"/"+committedFile, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "out.dat")
				if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
				if committedFile == "empty" {
					if err := os.WriteFile(committedPath(path), nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				ctx, logs := logCtx()
				d, err := openRaw(ctx, path, true)
				if err != nil {
					t.Fatalf("Open: %v", err)
				}
				if err := d.Teardown(ctx); err != nil {
					t.Fatal(err)
				}
				if got := readFile(t, path); got != tc.keep {
					t.Fatalf("output = %q, want %q", got, tc.keep)
				}
				w := warnings(t, logs)
				removed := len(tc.content) - len(tc.keep)
				if (removed > 0) != (len(w) == 1) {
					t.Fatalf("warnings = %v for %d bytes removed", w, removed)
				}
				if removed > 0 && (w[0]["allowTruncateUncommitted"] != true || !strings.Contains(w[0]["message"].(string), "allowTruncateUncommitted")) {
					t.Fatalf("warning does not name the setting: %v", w[0])
				}
			})
		}
	}
}

// Even with the opt-in, a record format that can put a newline inside a record
// never gets a cut at the last newline: that would keep a fragment.
func TestDestination_AllowTruncateUncommittedKeepsFormatRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.txt")
	const content = "rec\nord\npartial"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Destination{config: DestinationConfig{Config: Config{Path: path}, AllowTruncateUncommitted: true}}
	d.config.RecordFormat = ptr("other")
	err := d.Open(context.Background())
	wantCoded(t, err, ErrCodeOutputTailUnterminated, path)
	if got := readFile(t, path); got != content {
		t.Fatalf("Open changed the output: %q", got)
	}
}

// A record that cannot be encoded fails the Write, not the process
// (opencdc.Record.Bytes panics): the records before it are durably written and
// counted, nothing of it or of the records after it is, and the destination
// keeps working. Acceptance case DST-12 checks the count against a poison
// record; this checks the bytes.
func TestDestination_WriteStopsAtRecordThatCannotBeEncoded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.jsonl")
	ctx := context.Background()
	d := openDest(ctx, t, path)

	poison := benchmarkRecord(9)
	poison.Payload.After = opencdc.StructuredData{"x": make(chan int)}
	n, err := d.Write(ctx, []opencdc.Record{benchmarkRecord(1), benchmarkRecord(2), poison, benchmarkRecord(3)})
	if err == nil || n != 2 {
		t.Fatalf("Write = %d, %v; want 2 and an error", n, err)
	}
	if !strings.Contains(err.Error(), "record 2 of 4") {
		t.Fatalf("error does not say which record: %v", err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2))
	if got, size := readCommitted(t, path), int64(len(readFile(t, path))); got != size {
		t.Fatalf("committed length %d, want the output size %d (the acknowledged prefix must be committed)", got, size)
	}
	writeAll(t, d, benchmarkRecord(3)) // redelivery of the nacked records
	if err := d.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	assertWholeRecords(t, path, benchmarkRecord(1), benchmarkRecord(2), benchmarkRecord(3))
}
