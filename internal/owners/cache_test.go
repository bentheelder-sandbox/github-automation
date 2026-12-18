// Copyright 2026 The Agent Substrate Authors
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

package owners

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	gh "github.com/agent-substrate/github-automation/internal/github"
)

type countingCacheReader struct {
	listCalls    atomic.Int32
	nonRecCalls  atomic.Int32
	fileCalls    atomic.Int32
	gate         chan struct{}
	failFirst    atomic.Bool
	entries      []gh.TreeEntry
	fileContents []byte
}

func (r *countingCacheReader) GetBranchHeadSHA(context.Context, string, string, string) (string, error) {
	return "sha1", nil
}

func (r *countingCacheReader) ListTree(context.Context, string, string, string) ([]gh.TreeEntry, bool, error) {
	if r.gate != nil {
		<-r.gate
	}
	r.listCalls.Add(1)
	if r.failFirst.CompareAndSwap(true, false) {
		return nil, false, errors.New("transient tree error")
	}
	return r.entries, false, nil
}

func (r *countingCacheReader) ListTreeNonRecursive(context.Context, string, string, string) ([]gh.TreeEntry, bool, error) {
	r.nonRecCalls.Add(1)
	return r.entries, false, nil
}

func (r *countingCacheReader) GetFileRaw(context.Context, string, string, string, string) ([]byte, error) {
	if r.gate != nil {
		<-r.gate
	}
	r.fileCalls.Add(1)
	return r.fileContents, nil
}

func (r *countingCacheReader) IsNotFound(error) bool { return false }

func TestReadCache(t *testing.T) {
	cache := NewReadCache()
	reader := &countingCacheReader{
		gate:         make(chan struct{}),
		entries:      []gh.TreeEntry{{Path: "OWNERS", Type: "blob", Mode: "100644"}},
		fileContents: []byte("approvers:\n  - alice\n"),
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := 0; i < workers; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			entries, _, err := cache.ListTree(context.Background(), reader, "o", "r", "sha1")
			if err != nil {
				errs <- err
				return
			}
			// Mutate returned slice to verify clone isolation.
			entries[0].Path = "MUTATED"
		}()
		go func() {
			defer wg.Done()
			data, err := cache.GetFileRaw(context.Background(), reader, "o", "r", "sha1", "OWNERS")
			if err != nil {
				errs <- err
				return
			}
			data[0] = 'X'
		}()
	}
	close(reader.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("unexpected concurrent cache error: %v", err)
	}
	if got := reader.listCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight ListTree call, got %d", got)
	}
	if got := reader.fileCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight GetFileRaw call, got %d", got)
	}

	// Verify cached values were not mutated by callers.
	entries, _, err := cache.ListTree(context.Background(), reader, "o", "r", "sha1")
	if err != nil || entries[0].Path != "OWNERS" {
		t.Fatalf("expected isolated ListTree cache entry, got %+v err=%v", entries, err)
	}
	data, err := cache.GetFileRaw(context.Background(), reader, "o", "r", "sha1", "OWNERS")
	if err != nil || string(data) != "approvers:\n  - alice\n" {
		t.Fatalf("expected isolated GetFileRaw cache entry, got %q err=%v", string(data), err)
	}

	// Verify ListTreeNonRecursive caches independently and errors are not cached.
	reader2 := &countingCacheReader{entries: []gh.TreeEntry{{Path: "OWNERS", Type: "blob", Mode: "100644"}}}
	reader2.failFirst.Store(true)
	if _, _, err := cache.ListTree(context.Background(), reader2, "o", "r", "sha2"); err == nil {
		t.Fatal("expected first ListTree call on sha2 to fail")
	}
	if _, _, err := cache.ListTree(context.Background(), reader2, "o", "r", "sha2"); err != nil {
		t.Fatalf("expected second ListTree call after error not to be cached, got %v", err)
	}
	if got := reader2.listCalls.Load(); got != 2 {
		t.Fatalf("expected 2 ListTree calls across error + retry, got %d", got)
	}
	if _, _, err := cache.ListTreeNonRecursive(context.Background(), reader2, "o", "r", "tree1"); err != nil {
		t.Fatalf("ListTreeNonRecursive failed: %v", err)
	}
	if _, _, err := cache.ListTreeNonRecursive(context.Background(), reader2, "o", "r", "tree1"); err != nil {
		t.Fatalf("cached ListTreeNonRecursive failed: %v", err)
	}
	if got := reader2.nonRecCalls.Load(); got != 1 {
		t.Fatalf("expected 1 cached ListTreeNonRecursive call, got %d", got)
	}
}

type countingBlobReader struct {
	mu          sync.Mutex
	calls       int
	fetchedSHAs []string
	gate        chan struct{}
	failOnce    bool
	omitSHA     string
	blobs       map[string]gh.BlobObject
}

func (r *countingBlobReader) GetBlobsBySHA(_ context.Context, _, _ string, shas []string) (map[string]gh.BlobObject, error) {
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	r.calls++
	r.fetchedSHAs = append(r.fetchedSHAs, shas...)
	fail := r.failOnce
	r.failOnce = false
	omit := r.omitSHA
	r.mu.Unlock()
	if fail {
		return nil, errors.New("transient graphql error")
	}
	out := make(map[string]gh.BlobObject, len(shas))
	for _, s := range shas {
		if s == omit {
			continue
		}
		if b, ok := r.blobs[s]; ok {
			out[s] = b
		}
	}
	return out, nil
}

func TestReadCacheBlobs(t *testing.T) {
	cache := NewReadCache()
	reader := &countingBlobReader{
		gate: make(chan struct{}),
		blobs: map[string]gh.BlobObject{
			"b1": {ByteSize: 10, Text: "text-b1", HasText: true},
			"b2": {ByteSize: 10, Text: "text-b2", HasText: true},
			"b3": {ByteSize: 10, Text: "text-b3", HasText: true},
		},
	}

	// Overlapping concurrent requests deduplicate shared blob SHAs via singleflight.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			got, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{"b1", "b2", "b1"})
			if err != nil {
				errs <- err
				return
			}
			if got["b1"].Text != "text-b1" || got["b2"].Text != "text-b2" {
				errs <- errors.New("unexpected blob content for b1/b2")
			}
		}()
		go func() {
			defer wg.Done()
			got, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{"b2", "b3"})
			if err != nil {
				errs <- err
				return
			}
			if got["b2"].Text != "text-b2" || got["b3"].Text != "text-b3" {
				errs <- errors.New("unexpected blob content for b2/b3")
			}
		}()
	}
	close(reader.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("unexpected concurrent blob cache error: %v", err)
	}
	// Each unique blob SHA should have been fetched exactly once across all 8 goroutines.
	if len(reader.fetchedSHAs) != 3 {
		t.Fatalf("expected 3 total blob SHA fetches across overlapping concurrent calls, got %d (%v)", len(reader.fetchedSHAs), reader.fetchedSHAs)
	}

	// Partial hit only fetches the new SHA.
	reader.blobs["b4"] = gh.BlobObject{ByteSize: 10, Text: "text-b4", HasText: true}
	reader.fetchedSHAs = nil
	got, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{"b1", "b4"})
	if err != nil || got["b1"].Text != "text-b1" || got["b4"].Text != "text-b4" {
		t.Fatalf("partial hit failed: got=%+v err=%v", got, err)
	}
	if len(reader.fetchedSHAs) != 1 || reader.fetchedSHAs[0] != "b4" {
		t.Fatalf("expected only uncached b4 to be fetched, got %v", reader.fetchedSHAs)
	}

	// Errors and missing blobs fail closed and are not cached.
	reader.blobs["b5"] = gh.BlobObject{ByteSize: 10, Text: "text-b5", HasText: true}
	reader.failOnce = true
	if _, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{"b5"}); err == nil {
		t.Fatal("expected first b5 fetch to fail")
	}
	if got, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{"b5"}); err != nil || got["b5"].Text != "text-b5" {
		t.Fatalf("expected b5 retry after error to succeed, got=%+v err=%v", got, err)
	}
	reader.omitSHA = "b6"
	if _, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{"b6"}); err == nil {
		t.Fatal("expected omitted blob in batch response to fail closed")
	}
	if _, err := cache.GetBlobsBySHA(context.Background(), reader, "o", "r", []string{""}); err == nil {
		t.Fatal("expected empty blob SHA to fail closed")
	}
}
