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
	"bufio"
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/conduitio/conduit-commons/opencdc"
	sdk "github.com/conduitio/conduit-connector-sdk"
)

// TestAcceptanceV2 runs acceptance suite v2 (SDK v0.18.2, revision 2.1.0).
func TestAcceptanceV2(t *testing.T) {
	testFile := fmt.Sprintf("%v/acceptance-v2-%d.txt", t.TempDir(), time.Now().UnixNano())
	sdk.AcceptanceTestV2(t, acceptanceV2Driver{
		path: testFile,
		ConfigurableAcceptanceTestDriver: sdk.ConfigurableAcceptanceTestDriver{
			Config: sdk.ConfigurableAcceptanceTestDriverConfig{
				Connector:         Connector,
				SourceConfig:      map[string]string{"path": testFile},
				DestinationConfig: map[string]string{"path": testFile},
				BeforeTest:        func(t *testing.T) { removeOutput(t, testFile) },
				AfterTest:         func(t *testing.T) { removeOutput(t, testFile) },
				ReadTimeout:       time.Second,
				WriteTimeout:      time.Second,
			},
		},
	})
}

func removeOutput(t *testing.T, path string) {
	t.Helper()
	for _, p := range []string{path, committedPath(path)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

type acceptanceV2Driver struct {
	sdk.ConfigurableAcceptanceTestDriver
	path string
}

var (
	_ sdk.AcceptanceReadAllDriver         = acceptanceV2Driver{}
	_ sdk.AcceptancePoisonRecordGenerator = acceptanceV2Driver{}
)

// ReadAllFromDestination returns every line of the output, duplicates
// included. Like the source does, it returns a line as the raw payload of a
// record: the destination stores each whole record, serialized, as one line,
// which the suite recognizes (see its v2WholeID).
func (d acceptanceV2Driver) ReadAllFromDestination(t *testing.T) []opencdc.Record {
	t.Helper()
	f, err := os.Open(d.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []opencdc.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		out = append(out, opencdc.Record{
			Payload: opencdc.Change{After: opencdc.RawData(bytes.Clone(sc.Bytes()))},
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// GeneratePoisonRecord returns a record that cannot be serialized: its payload
// holds a channel, which no record format can encode.
func (d acceptanceV2Driver) GeneratePoisonRecord(t *testing.T, op opencdc.Operation) opencdc.Record {
	r := d.GenerateRecord(t, op)
	r.Payload.After = opencdc.StructuredData{"poison": make(chan int)}
	return r
}
