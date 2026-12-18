package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// The file storage sizes a file to its full length when it first writes to
// it. On NTFS that reserves the whole file (88 GB for a 4K remux) even though
// a stream only touches what is watched, unless the file is sparse. NTFS has
// no sparse-by-default, so sparseStorage creates every file of a torrent as an
// empty sparse file before the file storage opens it; only written ranges then
// take disk space. Unix filesystems leave holes on their own.
type sparseStorage struct {
	storage.ClientImplCloser
	base string
}

func newSparseFileStorage(base string) sparseStorage {
	return sparseStorage{
		ClientImplCloser: storage.NewFileOpts(storage.NewFileClientOpts{
			ClientBaseDir:   base,
			TorrentDirMaker: func(base string, _ *metainfo.Info, ih metainfo.Hash) string { return torrentDir(base, ih) },
			FilePathMaker:   func(o storage.FilePathMakerOpts) string { return relFilePath(o.Info, o.File) },
			// Mapped files are sized up front; plain writes only extend a file
			// as far as they reach, which keeps the sparse files small.
			DisableMmap: true,
		}),
		base: base,
	}
}

func torrentDir(base string, ih metainfo.Hash) string { return filepath.Join(base, ih.HexString()) }

// relFilePath is where a file lives inside its torrent directory: the torrent
// name, then the file's own path (the file storage's default layout).
func relFilePath(info *metainfo.Info, fi *metainfo.FileInfo) string {
	var parts []string
	if info.BestName() != metainfo.NoName {
		parts = append(parts, info.BestName())
	}
	return filepath.Join(append(parts, fi.BestPath()...)...)
}

func (s sparseStorage) OpenTorrent(ctx context.Context, info *metainfo.Info, ih metainfo.Hash) (storage.TorrentImpl, error) {
	dir := torrentDir(s.base, ih)
	for _, fi := range info.UpvertedFiles() {
		if fi.Length == 0 || strings.ContainsRune(fi.Attr, 'p') { // empty and BEP 47 padding files
			continue
		}
		p := filepath.Join(dir, relFilePath(info, &fi))
		if !strings.HasPrefix(p, dir+string(filepath.Separator)) {
			continue // the file storage rejects paths escaping the torrent directory
		}
		// Incomplete files are written as "<name>.part" and renamed when done.
		if err := createSparse(p+".part", p); err != nil {
			return storage.TorrentImpl{}, err
		}
	}
	return s.ClientImplCloser.OpenTorrent(ctx, info, ih)
}

// createSparse creates path as an empty sparse file unless it or done exists,
// so data already on disk is never touched.
func createSparse(path, done string) error {
	for _, p := range []string{done, path} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	err = setSparse(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
