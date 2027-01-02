package appspec

import (
	"io/fs"
	"strings"
	"time"
)

// memory is a package's files by name.
type memory map[string]string

func (m memory) Open(name string) (fs.File, error) {
	text, ok := m[name]
	if !fs.ValidPath(name) || !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}

	return &memoryFile{name: name, Reader: strings.NewReader(text)}, nil
}

type memoryFile struct {
	*strings.Reader

	name string
}

func (f *memoryFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *memoryFile) Close() error               { return nil }
func (f *memoryFile) Name() string               { return f.name }
func (f *memoryFile) Mode() fs.FileMode          { return 0o444 }
func (f *memoryFile) ModTime() time.Time         { return time.Time{} }
func (f *memoryFile) IsDir() bool                { return false }
func (f *memoryFile) Sys() any                   { return nil }
