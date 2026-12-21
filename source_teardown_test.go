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
	"path/filepath"
	"testing"
	"time"

	"github.com/conduitio/conduit-commons/config"
	sdk "github.com/conduitio/conduit-connector-sdk"
)

// TestSource_TeardownWhileReadBlocked drives the real SDK middleware with a
// Read parked in the follower's poll wait (the file has no new line), then
// calls Teardown. The caller never cancels the Read, so only Teardown can end
// it. The two subtests cover different paths:
//
//   - "batching" (read-ahead on) covers the SDK v0.18.4 Teardown contract. The
//     connector's Read runs in the SDK's read-ahead goroutine, and Teardown
//     cancels its context and waits for it (30 s bound) before the connector's
//     own Teardown runs. Read must return as soon as its context ends. If it
//     ignored its context, the SDK would give up after 30 s and skip the
//     connector's Teardown, leaking the file descriptor. Removing the ctx
//     handling in follower.next and follower.sleep fails this subtest.
//   - "no batching" (passthrough) does not exercise ctx handling. With batching
//     off the SDK neither cancels nor waits for Read in Teardown
//     (ConduitIO/conduit-connector-sdk#453), so the connector's Teardown runs
//     while Read is still in flight. Read ends because Teardown closes the
//     follower and the next step returns errFollowerClosed. This subtest covers
//     that close-while-Read path: mu and the closed flag keep the overlap
//     safe. It passes with the ctx handling removed.
func TestSource_TeardownWhileReadBlocked(t *testing.T) {
	for name, batch := range map[string]string{"no batching": "0", "batching": "10"} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "f.txt")
			writeFile(t, p, "a\n")

			inner := newSource()
			src := sdk.SourceWithMiddleware(inner)
			delay := "0"
			if batch != "0" {
				delay = "50ms" // size with no delay would wait for a full batch
			}
			cfg := config.Config{"path": p, "sdk.batch.size": batch, "sdk.batch.delay": delay}
			ctx := context.Background()
			if err := sdk.Util.ParseConfig(ctx, cfg, src.Config(), Connector.NewSpecification().SourceParams); err != nil {
				t.Fatal(err)
			}
			if err := src.Open(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := readOne(ctx, src); err != nil { // consume "a"; the next read waits
				t.Fatal(err)
			}

			readDone := make(chan error, 1)
			go func() {
				_, err := readOne(ctx, src) // the caller never cancels: only Teardown can stop it
				readDone <- err
			}()
			time.Sleep(200 * time.Millisecond) // let it park in the poll wait

			start := time.Now()
			tdDone := make(chan error, 1)
			go func() { tdDone <- src.Teardown(ctx) }()
			select {
			case err := <-tdDone:
				if err != nil {
					t.Fatalf("Teardown: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Teardown did not return within 5s while a Read was blocked")
			}
			t.Logf("Teardown returned after %v", time.Since(start))

			select {
			case err := <-readDone:
				t.Logf("Read returned: %v", err)
			case <-time.After(time.Second):
				t.Fatal("Read still running after Teardown")
			}
			inner.fol.mu.Lock()
			closed := inner.fol.closed && inner.fol.f == nil
			inner.fol.mu.Unlock()
			if !closed {
				t.Fatal("the connector's Teardown did not run or did not close the file")
			}
		})
	}
}

// TestSource_TeardownWithoutOpen: Teardown on a source that was never opened
// (or whose Open failed) must not panic and must return nil.
func TestSource_TeardownWithoutOpen(t *testing.T) {
	if err := newSource().Teardown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
