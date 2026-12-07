package manager

import (
	"archive/zip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// compressHook is called after each file is added (tests).
var compressHook func()

// storedExt are already compressed; they are stored, not deflated again.
var storedExt = map[string]bool{".zip": true, ".gz": true, ".tgz": true, ".txz": true, ".xz": true, ".bz2": true, ".zst": true}

// zipAndRemove writes dir (relative to base) into the zip archive target,
// with entries named dir/..., and removes each source file as soon as it is
// in the archive, so the peak disk use is about one copy of the bundle
// (zip -r keeps every source until the end, zip -rm deletes them only after
// the archive is complete). The source tree is gone afterwards. On error the
// partial archive is removed; files not yet added stay.
func zipAndRemove(target, base, dir string) (err error) {
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	defer func() {
		if cerr := zw.Close(); err == nil {
			err = cerr
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(target)
		}
	}()

	root := filepath.Join(base, dir)
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, rerr := filepath.Rel(base, path)
		if rerr != nil {
			return rerr
		}
		name := filepath.ToSlash(rel)
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if d.IsDir() {
			h, herr := zip.FileInfoHeader(info)
			if herr != nil {
				return herr
			}
			h.Name = name + "/"
			_, cerr := zw.CreateHeader(h)
			return cerr
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if aerr := addFile(zw, path, name, info); aerr != nil {
			return aerr
		}
		if rmErr := os.Remove(path); rmErr != nil {
			return rmErr
		}
		if compressHook != nil {
			compressHook()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(root)
}

func addFile(zw *zip.Writer, path, name string, info fs.FileInfo) error {
	h, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	h.Name = name
	h.Method = zip.Deflate
	if storedExt[strings.ToLower(filepath.Ext(path))] {
		h.Method = zip.Store
	}
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err := io.Copy(w, f); err != nil {
		return err
	}
	// the file's bytes are written to the archive before the source goes
	return zw.Flush()
}
