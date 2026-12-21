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

// TestSource_TeardownWhileReadBlocked drives the real SDK middleware (SDK
// v0.18.4 Teardown contract): a Read parked in the follower's poll wait (the
// file has no new line) must return as soon as Teardown cancels its context,
// well inside the SDK's 30 s reader-exit timeout, and the connector's own
// Teardown must then run and close the file. If Read ignored its context the
// SDK would give up after 30 s and skip the connector Teardown, leaking the
// file descriptor.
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
