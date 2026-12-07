// Package sourcebuckettest provides an in-memory source bucket for tests.
package sourcebuckettest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/team-loco/loco/api/pkg/sourcebucket"
)

var (
	errDelete = errors.New("fake delete failure")
	errPut    = errors.New("fake put failure")
)

// Bucket keeps objects in memory and records presigns and deletes.
type Bucket struct {
	// OnDelete runs at the start of every Delete; set it before the bucket is shared.
	OnDelete func(key string)

	mu          sync.Mutex
	objects     map[string]int64
	contents    map[string][]byte
	modified    map[string]time.Time
	presigned   map[string]int64
	gets        map[string]time.Duration
	deletes     map[string]int
	deleteFails map[string]int
	putFails    map[string]int
}

func New() *Bucket {
	return &Bucket{
		objects:     map[string]int64{},
		contents:    map[string][]byte{},
		modified:    map[string]time.Time{},
		presigned:   map[string]int64{},
		gets:        map[string]time.Duration{},
		deletes:     map[string]int{},
		deleteFails: map[string]int{},
		putFails:    map[string]int{},
	}
}

func (b *Bucket) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gets[key] = ttl
	return "https://bucket.test/" + key + "?get", nil
}

func (b *Bucket) PresignPut(_ context.Context, key string, size int64, _ time.Duration) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.presigned[key] = size
	return "https://bucket.test/" + key + "?signed", nil
}

func (b *Bucket) ObjectSize(_ context.Context, key string) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	size, ok := b.objects[key]
	if !ok {
		return 0, sourcebucket.ErrObjectNotFound
	}
	return size, nil
}

// Delete fails while FailDeletes has failures left for key.
func (b *Bucket) Delete(_ context.Context, key string) error {
	if b.OnDelete != nil {
		b.OnDelete(key)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deleteFails[key] > 0 {
		b.deleteFails[key]--
		return errDelete
	}
	b.deletes[key]++
	delete(b.objects, key)
	delete(b.contents, key)
	delete(b.modified, key)
	return nil
}

func (b *Bucket) List(
	_ context.Context,
	prefix, startAfter string,
	limit int32,
) ([]sourcebucket.Object, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := make([]string, 0, len(b.objects))
	for key := range b.objects {
		if strings.HasPrefix(key, prefix) && key > startAfter {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	more := len(keys) > int(limit)
	if more {
		keys = keys[:limit]
	}
	objects := make([]sourcebucket.Object, 0, len(keys))
	for _, key := range keys {
		objects = append(objects, sourcebucket.Object{Key: key, LastModified: b.modified[key]})
	}
	return objects, more, nil
}

// Put stores body under key and keeps its bytes for Content; it fails while FailPuts has failures left.
func (b *Bucket) Put(_ context.Context, key string, body io.Reader, size int64) error {
	b.mu.Lock()
	if b.putFails[key] > 0 {
		b.putFails[key]--
		b.mu.Unlock()
		return errPut
	}
	b.mu.Unlock()
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("put %s: read %d bytes, want %d", key, len(data), size)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = size
	b.contents[key] = data
	b.modified[key] = time.Now()
	return nil
}

// Content returns the bytes Put stored under key.
func (b *Bucket) Content(key string) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.contents[key]
}

func (b *Bucket) Upload(key string, size int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = size
	b.modified[key] = time.Now()
}

// UploadAt stores an empty object last modified at.
func (b *Bucket) UploadAt(key string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = 0
	b.modified[key] = at
}

// FailPuts makes the next n puts of key fail.
func (b *Bucket) FailPuts(key string, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.putFails[key] = n
}

// FailDeletes makes the next n deletes of key fail.
func (b *Bucket) FailDeletes(key string, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deleteFails[key] = n
}

func (b *Bucket) Has(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.objects[key]
	return ok
}

// DeleteCount reports how many deletes of key succeeded.
func (b *Bucket) DeleteCount(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deletes[key]
}

// Presigned returns the size of every upload URL presigned so far, by key.
func (b *Bucket) Presigned() map[string]int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.presigned)
}

// GetTTL returns the lifetime of the last download URL presigned for key.
func (b *Bucket) GetTTL(key string) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gets[key]
}
