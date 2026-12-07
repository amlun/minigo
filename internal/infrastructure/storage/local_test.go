//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	filestore "minigo/internal/domain/storage"
)

func storageTestRoot(t *testing.T) string {
	t.Helper()
	// macOS's temporary directory may itself have a symlink ancestor. Give the
	// no-follow backend a real directory; explicit symlink cases are tested below.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func testLocal(t *testing.T, root string, maxBytes int64) *Local {
	t.Helper()
	store, err := NewLocal(root, maxBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func readLocal(t *testing.T, store *Local, ownerID int64, key string) (filestore.Object, []byte) {
	t.Helper()
	object, reader, err := store.Open(context.Background(), ownerID, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return object, data
}

func assertOwnerFiles(t *testing.T, root string, ownerID int64, want int) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, strconv.FormatInt(ownerID, 10)))
	if errors.Is(err, os.ErrNotExist) && want == 0 {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != want {
		t.Fatalf("owner directory contains %d files, want %d: %v", len(entries), want, entries)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".upload-") {
			t.Fatalf("incomplete upload retained: %s", entry.Name())
		}
	}
}

func TestLocalRoundTripPersistenceIsolationAndDelete(t *testing.T) {
	root := storageTestRoot(t)
	store := testLocal(t, root, 0)
	ctx := context.Background()
	content := bytes.Repeat([]byte("private file content\n"), 80)
	object, err := store.Put(ctx, 17, "报告.txt", bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	if !ValidKey(object.Key) || object.Name != "报告.txt" || object.ContentType != "text/plain; charset=utf-8" || object.Size != int64(len(content)) {
		t.Fatalf("unexpected upload metadata: %+v", object)
	}
	got, data := readLocal(t, store, 17, object.Key)
	if got != object || !bytes.Equal(data, content) {
		t.Fatalf("round trip: metadata=%+v content=%q", got, data)
	}
	for path, permission := range map[string]os.FileMode{
		root:                                  0700,
		filepath.Join(root, "17"):             0700,
		filepath.Join(root, "17", object.Key): 0600,
	} {
		stat, err := os.Stat(path)
		if err != nil || stat.Mode().Perm() != permission {
			t.Fatalf("private permissions for %s: %v, %v", path, stat, err)
		}
	}
	if _, reader, err := store.Open(ctx, 18, object.Key); !errors.Is(err, filestore.ErrNotFound) || reader != nil {
		t.Fatalf("other owner opened object: %v", err)
	}
	if err := store.Delete(ctx, 18, object.Key); !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("other owner deleted object: %v", err)
	}
	duplicate, err := store.Put(ctx, 17, object.Name, bytes.NewReader(content))
	if err != nil || duplicate.Key == object.Key {
		t.Fatalf("same-name upload overwrote an object: %+v %v", duplicate, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = testLocal(t, root, 0)
	got, data = readLocal(t, store, 17, object.Key)
	if got != object || !bytes.Equal(data, content) {
		t.Fatal("object did not survive reopening the backend")
	}
	if err := store.Delete(ctx, 17, object.Key); err != nil {
		t.Fatal(err)
	}
	if _, reader, err := store.Open(ctx, 17, object.Key); !errors.Is(err, filestore.ErrNotFound) || reader != nil {
		t.Fatalf("deleted object still readable: %v", err)
	}
	if err := store.Delete(ctx, 17, object.Key); !errors.Is(err, filestore.ErrNotFound) {
		t.Fatalf("deleting missing object: %v", err)
	}
	assertOwnerFiles(t, root, 17, 1)
}

func TestLocalValidatesConfigurationAndInput(t *testing.T) {
	root := storageTestRoot(t)
	for _, limit := range []int64{-1, math.MaxInt64} {
		if _, err := NewLocal(root, limit, nil); !errors.Is(err, filestore.ErrInvalidFile) {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
	for _, allowed := range [][]string{{}, {"*/*"}, {"text"}, {"text/plain\r\ninjected"}} {
		if _, err := NewLocal(root, 1, allowed); !errors.Is(err, filestore.ErrUnsupportedType) {
			t.Fatalf("allowlist %q: %v", allowed, err)
		}
	}
	store := testLocal(t, root, 16)
	ctx := context.Background()
	for _, filename := range []string{"", ".", "..", "../escape", "dir/file.txt", `dir\file.txt`, "line\n.txt", "\x00", string([]byte{0xff}), strings.Repeat("x", 256)} {
		if _, err := store.Put(ctx, 1, filename, strings.NewReader("content")); !errors.Is(err, filestore.ErrInvalidFile) {
			t.Fatalf("filename %q: %v", filename, err)
		}
	}
	if _, err := store.Put(ctx, 1, "empty.txt", strings.NewReader("")); !errors.Is(err, filestore.ErrInvalidFile) {
		t.Fatalf("empty file: %v", err)
	}
	if _, err := store.Put(ctx, 1, "nil.txt", nil); !errors.Is(err, filestore.ErrInvalidFile) {
		t.Fatalf("nil source: %v", err)
	}
	for _, ownerID := range []int64{0, -1} {
		if _, err := store.Put(ctx, ownerID, "file.txt", strings.NewReader("content")); !errors.Is(err, filestore.ErrInvalidFile) {
			t.Fatalf("owner %d: %v", ownerID, err)
		}
	}
	if _, err := store.Put(ctx, 1, "looks-safe.txt", strings.NewReader("<html>")); !errors.Is(err, filestore.ErrUnsupportedType) {
		t.Fatalf("content sniffing trusted filename: %v", err)
	}
	assertOwnerFiles(t, root, 1, 0)
}

func TestLocalEnforcesExactSizeLimitAndCleansFailures(t *testing.T) {
	for _, limit := range []int64{3, 512, 1024} {
		t.Run(strconv.FormatInt(limit, 10), func(t *testing.T) {
			root := storageTestRoot(t)
			store := testLocal(t, root, limit)
			ctx := context.Background()
			object, err := store.Put(ctx, 1, "exact.txt", strings.NewReader(strings.Repeat("a", int(limit))))
			if err != nil || object.Size != limit {
				t.Fatalf("exact limit: %+v %v", object, err)
			}
			if _, err := store.Put(ctx, 1, "too-large.txt", strings.NewReader(strings.Repeat("a", int(limit)+1))); !errors.Is(err, filestore.ErrTooLarge) {
				t.Fatalf("limit plus one: %v", err)
			}
			assertOwnerFiles(t, root, 1, 1)
		})
	}
	root := storageTestRoot(t)
	store := testLocal(t, root, 2048)
	sourceErr := errors.New("source failed")
	for _, prefix := range []int{0, 100, 600} {
		src := io.MultiReader(strings.NewReader(strings.Repeat("a", prefix)), storageErrorReader{sourceErr})
		if _, err := store.Put(context.Background(), 1, "failed.txt", src); !errors.Is(err, sourceErr) {
			t.Fatalf("source failure after %d bytes: %v", prefix, err)
		}
		assertOwnerFiles(t, root, 1, 0)
	}
	ctx, cancel := context.WithCancel(context.Background())
	src := io.MultiReader(strings.NewReader(strings.Repeat("a", 600)), storageCancelReader{cancel})
	if _, err := store.Put(ctx, 1, "canceled.txt", src); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled in-progress upload: %v", err)
	}
	assertOwnerFiles(t, root, 1, 0)
}

type storageErrorReader struct{ err error }

func (r storageErrorReader) Read([]byte) (int, error) { return 0, r.err }

type storageCancelReader struct{ cancel context.CancelFunc }

func (r storageCancelReader) Read([]byte) (int, error) { r.cancel(); return 0, io.EOF }

func TestLocalRejectsTraversalSymlinksAndHardlinks(t *testing.T) {
	root, outside := storageTestRoot(t), storageTestRoot(t)
	store := testLocal(t, root, 0)
	ctx := context.Background()
	object, err := store.Put(ctx, 1, "file.txt", strings.NewReader("private"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", ".", "..", "../" + object.Key, object.Key + "/other", `..\` + object.Key, strings.Repeat("A", 32), strings.Repeat("g", 32)} {
		if _, reader, err := store.Open(ctx, 1, key); !errors.Is(err, filestore.ErrNotFound) || reader != nil {
			t.Fatalf("unsafe key %q opened: %v", key, err)
		}
		if err := store.Delete(ctx, 1, key); !errors.Is(err, filestore.ErrNotFound) {
			t.Fatalf("unsafe key %q deleted: %v", key, err)
		}
	}
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("outside content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "2")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, 2, "escape.txt", strings.NewReader("escape")); !errors.Is(err, filestore.ErrUnsafePath) {
		t.Fatalf("symlink owner accepted: %v", err)
	}
	if _, reader, err := store.Open(ctx, 2, object.Key); !errors.Is(err, filestore.ErrUnsafePath) || reader != nil {
		t.Fatalf("symlink owner opened: %v", err)
	}
	for _, kind := range []string{"symlink", "hardlink", "directory"} {
		key := map[string]string{"symlink": strings.Repeat("a", 32), "hardlink": strings.Repeat("b", 32), "directory": strings.Repeat("c", 32)}[kind]
		path := filepath.Join(root, "1", key)
		switch kind {
		case "symlink":
			err = os.Symlink(victim, path)
		case "hardlink":
			err = os.Link(victim, path)
		case "directory":
			err = os.Mkdir(path, 0700)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, reader, err := store.Open(ctx, 1, key); !errors.Is(err, filestore.ErrUnsafePath) || reader != nil {
			t.Fatalf("%s opened: %v", kind, err)
		}
		if err := store.Delete(ctx, 1, key); !errors.Is(err, filestore.ErrUnsafePath) {
			t.Fatalf("%s deleted: %v", kind, err)
		}
	}
	if data, err := os.ReadFile(victim); err != nil || string(data) != "outside content" {
		t.Fatalf("outside target changed: %q %v", data, err)
	}
	if _, data := readLocal(t, store, 1, object.Key); string(data) != "private" {
		t.Fatal("valid object changed")
	}
}

func TestLocalRejectsSymlinkRootsAndPinsOpenedDirectory(t *testing.T) {
	base, outside := storageTestRoot(t), storageTestRoot(t)
	linked := filepath.Join(base, "linked")
	if err := os.Symlink(outside, linked); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", " ", string(filepath.Separator), linked, filepath.Join(linked, "nested")} {
		if store, err := NewLocal(path, 0, nil); !errors.Is(err, filestore.ErrUnsafePath) {
			if store != nil {
				_ = store.Close()
			}
			t.Fatalf("unsafe root %q: %v", path, err)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("symlink root created files outside: %v %v", entries, err)
	}
	root := filepath.Join(base, "private")
	store := testLocal(t, root, 0)
	original := filepath.Join(base, "original")
	// Both absolute paths are fixed children of this test's resolved temp root.
	if err := os.Rename(root, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	object, err := store.Put(context.Background(), 1, "pinned.txt", strings.NewReader("pinned"))
	if err != nil {
		t.Fatal(err)
	}
	if _, data := readLocal(t, store, 1, object.Key); string(data) != "pinned" {
		t.Fatal("pinned directory contents changed")
	}
	assertOwnerFiles(t, original, 1, 1)
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("root replacement escaped pinned directory: %v %v", entries, err)
	}
}

func TestLocalRejectsCorruptStoredObjects(t *testing.T) {
	root := storageTestRoot(t)
	store := testLocal(t, root, 32)
	if err := os.Mkdir(filepath.Join(root, "1"), 0700); err != nil {
		t.Fatal(err)
	}
	envelope := func(metadata string, payload []byte) []byte {
		header := make([]byte, len(fileMagic)+4)
		copy(header, fileMagic)
		binary.BigEndian.PutUint32(header[len(fileMagic):], uint32(len(metadata)))
		return append(append(header, metadata...), payload...)
	}
	metadata := `{"name":"file.txt","contentType":"text/plain; charset=utf-8"}`
	longHeader := envelope("", nil)
	binary.BigEndian.PutUint32(longHeader[len(fileMagic):], 4097)
	for i, test := range []struct {
		name string
		data []byte
	}{
		{"truncated header", []byte(fileMagic)},
		{"wrong magic", []byte("INVALID!\x00\x00\x00\x01{}content")},
		{"empty metadata", envelope("", []byte("content"))},
		{"oversized metadata", longHeader},
		{"invalid JSON", envelope("{", []byte("content"))},
		{"unsafe name", envelope(`{"name":"../escape","contentType":"text/plain"}`, []byte("content"))},
		{"unsafe content type", envelope(`{"name":"file.txt","contentType":"text/html"}`, []byte("content"))},
		{"empty content", envelope(metadata, nil)},
		{"oversized content", envelope(metadata, bytes.Repeat([]byte("a"), 33))},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := strings.Repeat("0", 31) + strconv.FormatInt(int64(i), 16)
			if err := os.WriteFile(filepath.Join(root, "1", key), test.data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, reader, err := store.Open(context.Background(), 1, key); !errors.Is(err, filestore.ErrInvalidFile) || reader != nil {
				t.Fatalf("corrupt object accepted: %v", err)
			}
		})
	}
}

func TestLocalCancellationAndClose(t *testing.T) {
	store := testLocal(t, storageTestRoot(t), 0)
	object, err := store.Put(context.Background(), 1, "file.txt", strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, reader, err := store.Open(ctx, 1, object.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	cancel()
	if n, err := reader.Read(make([]byte, 10)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled download read: %d %v", n, err)
	}
	if err := store.Delete(ctx, 1, object.Key); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled delete: %v", err)
	}
	if _, err := store.Put(ctx, 1, "new.txt", strings.NewReader("content")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled upload: %v", err)
	}
	if _, data := readLocal(t, store, 1, object.Key); string(data) != "content" {
		t.Fatal("canceled operation modified object")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, reader, err := store.Open(context.Background(), 1, object.Key); err == nil || reader != nil {
		t.Fatal("closed store opened object")
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close is not idempotent: %v", err)
	}
}

func TestLocalConcurrentIndependentObjects(t *testing.T) {
	root := storageTestRoot(t)
	store := testLocal(t, root, 0)
	var wg sync.WaitGroup
	for worker := 1; worker <= 8; worker++ {
		wg.Add(1)
		go func(ownerID int64) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				content := strings.Repeat(strconv.FormatInt(ownerID, 10), 700+i)
				object, err := store.Put(context.Background(), ownerID, "same-name.txt", strings.NewReader(content))
				if err != nil {
					t.Error(err)
					return
				}
				_, reader, err := store.Open(context.Background(), ownerID, object.Key)
				if err != nil {
					t.Error(err)
					return
				}
				got, readErr := io.ReadAll(reader)
				closeErr := reader.Close()
				if readErr != nil || closeErr != nil || string(got) != content {
					t.Errorf("concurrent round trip: %q %v %v", got, readErr, closeErr)
					return
				}
				if err := store.Delete(context.Background(), ownerID, object.Key); err != nil {
					t.Error(err)
					return
				}
			}
		}(int64(worker))
	}
	wg.Wait()
	for ownerID := int64(1); ownerID <= 8; ownerID++ {
		assertOwnerFiles(t, root, ownerID, 0)
	}
}
