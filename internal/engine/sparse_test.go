package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/anacrolix/torrent/metainfo"
)

// Playback touches the start and the end of a file first (container header and
// index). Writing those pieces must not reserve the whole file on disk.
func TestSparseStorageAllocatesOnlyWrittenRanges(t *testing.T) {
	const pieceLen = 1 << 20
	const videoLen = 2 << 30
	info := metainfo.Info{
		Name:        "Movie.2024.2160p",
		PieceLength: pieceLen,
		Files: []metainfo.FileInfo{
			{Path: []string{"Movie.2024.2160p.mkv"}, Length: videoLen},
			{Path: []string{"Movie.2024.2160p.srt"}, Length: 1000},
		},
	}
	info.Pieces = make([]byte, 20*((videoLen+1000+pieceLen-1)/pieceLen))
	ih := metainfo.HashBytes([]byte("sparse-test"))

	base := t.TempDir()
	s := newSparseFileStorage(base)
	defer s.Close()
	tor, err := s.OpenTorrent(context.Background(), &info, ih)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, info.NumPieces() - 2} { // first piece, last piece of the video
		p := info.Piece(i)
		if _, err := tor.Piece(p).WriteAt(make([]byte, p.Length()), 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := tor.Close(); err != nil {
		t.Fatal(err)
	}

	video := filepath.Join(torrentDir(base, ih), info.Name, "Movie.2024.2160p.mkv.part")
	st, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() < videoLen-2*pieceLen {
		t.Fatalf("last piece not written at its offset: size %d", st.Size())
	}
	if got := allocatedBytes(t, video); got > 16<<20 {
		t.Fatalf("%d MiB allocated on disk for 2 MiB written", got>>20)
	}
}
