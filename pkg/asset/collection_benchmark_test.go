package asset

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkSiblingDirectories(b *testing.B) {
	for _, n := range []int{16, 512, 1024} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			entries := make([]CapturedEntry, 1, 2*n+1)
			entries[0] = archiveRoot()
			for i := range n {
				path := fmt.Sprintf("dir%04d", i)
				entries = append(entries,
					CapturedEntry{InternalPath: path, Kind: EntryKindDirectory, Mode: "0755"},
					archiveFile(path+"/file", "x"),
				)
			}
			var collection Collection
			var id string
			b.ReportAllocs()
			for b.Loop() {
				data, err := completeCapturedEntries(slices.Clone(entries))
				if err != nil {
					b.Fatal(err)
				}
				assets := []CapturedAsset{{Name: "files", Entries: data}}
				id, err = assetSetID(assets)
				if err != nil {
					b.Fatal(err)
				}
				collection = Collection{}
				if err := collection.Add(&CapturedSet{ID: id, Assets: assets}); err != nil {
					b.Fatal(err)
				}
			}
			got := collection.sets[id].Assets[0].Entries
			require.Equal(b, capturedEntryPaths(entries), capturedEntryPaths(got))
			require.Equal(b, []byte("x"), collection.blobs[contentSHA256([]byte("x"))])
		})
	}
}
