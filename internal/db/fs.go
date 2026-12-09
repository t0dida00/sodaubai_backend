package db

import "io/fs"

// mustSub returns the subdirectory dir of fsys; it only fails on an invalid
// path, which would be a programming error.
func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
