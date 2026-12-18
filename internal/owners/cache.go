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
	"slices"
	"sync"

	gh "github.com/agent-substrate/github-automation/internal/github"
)

type cachedTree struct {
	entries   []gh.TreeEntry
	truncated bool
}

func cloneCachedTree(t cachedTree) cachedTree {
	return cachedTree{entries: slices.Clone(t.entries), truncated: t.truncated}
}

type treeCacheKey struct {
	owner string
	repo  string
	sha   string
}

type fileCacheKey struct {
	owner    string
	repo     string
	ref      string
	filePath string
}

type flightCall[V any] struct {
	done chan struct{}
	val  V
	err  error
}

var errCacheFlightPanicked = errors.New("cached read panicked")

type flightMap[K comparable, V any] struct {
	mu     sync.Mutex
	values map[K]V
	flight map[K]*flightCall[V]
}

func newFlightMap[K comparable, V any]() *flightMap[K, V] {
	return &flightMap[K, V]{
		values: make(map[K]V),
		flight: make(map[K]*flightCall[V]),
	}
}

func (fm *flightMap[K, V]) do(ctx context.Context, key K, fn func() (V, error), clone func(V) V) (V, error) {
	fm.mu.Lock()
	if v, ok := fm.values[key]; ok {
		fm.mu.Unlock()
		return clone(v), nil
	}
	if call, ok := fm.flight[key]; ok {
		fm.mu.Unlock()
		select {
		case <-ctx.Done():
			var zero V
			return zero, ctx.Err()
		case <-call.done:
			if call.err != nil {
				var zero V
				return zero, call.err
			}
			return clone(call.val), nil
		}
	}
	call := &flightCall[V]{done: make(chan struct{})}
	fm.flight[key] = call
	fm.mu.Unlock()

	var (
		val       V
		err       error
		completed bool
	)
	defer func() {
		if !completed {
			call.err = errCacheFlightPanicked
		}
		fm.mu.Lock()
		delete(fm.flight, key)
		if completed && err == nil {
			fm.values[key] = clone(val)
		}
		fm.mu.Unlock()
		close(call.done)
	}()

	val, err = fn()
	call.val = val
	call.err = err
	completed = true

	if err != nil {
		var zero V
		return zero, err
	}
	return clone(val), nil
}

// ReadCache memoizes immutable SHA-addressed git tree and raw file reads across
// concurrent callers using singleflight deduplication.
//
// Precondition: callers must pass immutable commit or tree SHAs for sha, treeSHA,
// and ref (never mutable branch or tag names). Errors are never cached.
type ReadCache struct {
	trees  *flightMap[treeCacheKey, cachedTree]
	nonRec *flightMap[treeCacheKey, cachedTree]
	files  *flightMap[fileCacheKey, []byte]
}

// NewReadCache returns an empty thread-safe ReadCache.
func NewReadCache() *ReadCache {
	return &ReadCache{
		trees:  newFlightMap[treeCacheKey, cachedTree](),
		nonRec: newFlightMap[treeCacheKey, cachedTree](),
		files:  newFlightMap[fileCacheKey, []byte](),
	}
}

// ListTree caches recursive git tree listings keyed by immutable commit or tree SHA.
func (c *ReadCache) ListTree(ctx context.Context, r RepoReader, owner, repo, sha string) ([]gh.TreeEntry, bool, error) {
	t, err := c.trees.do(ctx, treeCacheKey{owner: owner, repo: repo, sha: sha}, func() (cachedTree, error) {
		entries, truncated, err := r.ListTree(ctx, owner, repo, sha)
		return cachedTree{entries: entries, truncated: truncated}, err
	}, cloneCachedTree)
	return t.entries, t.truncated, err
}

// ListTreeNonRecursive caches single-directory git tree listings keyed by immutable tree SHA.
func (c *ReadCache) ListTreeNonRecursive(ctx context.Context, r RepoReader, owner, repo, treeSHA string) ([]gh.TreeEntry, bool, error) {
	t, err := c.nonRec.do(ctx, treeCacheKey{owner: owner, repo: repo, sha: treeSHA}, func() (cachedTree, error) {
		entries, truncated, err := r.ListTreeNonRecursive(ctx, owner, repo, treeSHA)
		return cachedTree{entries: entries, truncated: truncated}, err
	}, cloneCachedTree)
	return t.entries, t.truncated, err
}

// GetFileRaw caches raw file reads keyed by immutable commit SHA and path.
func (c *ReadCache) GetFileRaw(ctx context.Context, r FileReader, owner, repo, ref, filePath string) ([]byte, error) {
	return c.files.do(ctx, fileCacheKey{owner: owner, repo: repo, ref: ref, filePath: filePath}, func() ([]byte, error) {
		return r.GetFileRaw(ctx, owner, repo, ref, filePath)
	}, slices.Clone[[]byte])
}
