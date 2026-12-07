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

//go:build unix

package file

import (
	"fmt"
	"os"
	"syscall"
)

// fileIdentity returns the device and inode of the open file f.
func fileIdentity(f *os.File) (fileIdent, error) {
	fi, err := f.Stat()
	if err != nil {
		return fileIdent{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fileIdent{}, fmt.Errorf("no device and inode for %q on this platform", f.Name())
	}
	//nolint:gosec,unconvert,nolintlint // identity bits, not arithmetic
	return fileIdent{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, nil
}
