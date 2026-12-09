// Package mediastore keeps our own copy of the images and videos of published
// posts. The source's address (media.src) stops working after a while, so each
// file is downloaded once and kept as a second address the pages fall back to.
package mediastore

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// Store is where the copies are kept. Dir keeps them in a folder of the
// machine the API runs on; an S3/R2 bucket would be another implementation.
type Store interface {
	// Put writes the file named key, replacing one that exists.
	Put(ctx context.Context, key string, r io.Reader) error
	// Open reads the file named key; os.ErrNotExist when there is none.
	Open(ctx context.Context, key string) (io.ReadSeekCloser, time.Time, error)
	// Delete removes the file named key; a missing file is not an error.
	Delete(ctx context.Context, key string) error
	// Keys lists every file.
	Keys(ctx context.Context) ([]string, error)
}

// keyPattern is the only shape of a file name: 32 random hex digits and an
// extension. Nothing else is ever read from or written to a store.
var keyPattern = regexp.MustCompile(`^[0-9a-f]{32}\.[a-z0-9]{2,4}$`)

// ValidKey reports whether key is a name this package gave to a file.
func ValidKey(key string) bool { return keyPattern.MatchString(key) }

var errInvalidKey = errors.New("mediastore: invalid key")

// Dir is a Store in one folder of the local disk.
type Dir struct{ Path string }

// NewDir creates the folder when needed.
func NewDir(path string) (Dir, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return Dir{}, err
	}
	return Dir{Path: path}, nil
}

func (d Dir) file(key string) (string, error) {
	if !ValidKey(key) {
		return "", errInvalidKey
	}
	return filepath.Join(d.Path, key), nil
}

func (d Dir) Put(_ context.Context, key string, r io.Reader) error {
	name, err := d.file(key)
	if err != nil {
		return err
	}
	// Written under another name first: a file with a key is always whole.
	tmp, err := os.CreateTemp(d.Path, "partial-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), name)
}

func (d Dir) Open(_ context.Context, key string) (io.ReadSeekCloser, time.Time, error) {
	name, err := d.file(key)
	if err != nil {
		return nil, time.Time{}, os.ErrNotExist
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, time.Time{}, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, time.Time{}, err
	}
	return f, info.ModTime(), nil
}

func (d Dir) Delete(_ context.Context, key string) error {
	name, err := d.file(key)
	if err != nil {
		return err
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d Dir) Keys(_ context.Context) ([]string, error) {
	entries, err := os.ReadDir(d.Path)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, e := range entries {
		if !e.IsDir() && ValidKey(e.Name()) {
			keys = append(keys, e.Name())
		}
	}
	return keys, nil
}
