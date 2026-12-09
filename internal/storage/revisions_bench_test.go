package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func BenchmarkRevisionIndex(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			index := revisionIndex{ArtifactID: fmt.Sprintf("%032x", size+1), IDs: make([]string, size)}
			for i := range index.IDs {
				index.IDs[i] = fmt.Sprintf("%032x", i+1)
			}
			head := revisionHead{ArtifactID: index.ArtifactID, Latest: index.IDs[size-1]}
			body, err := json.Marshal(index)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("decode_validate", func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					var decoded revisionIndex
					if err := json.Unmarshal(body, &decoded); err != nil {
						b.Fatal(err)
					}
					if err := validateRevisionIndex(head, decoded); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(len(body)), "B/record")
			})
			b.Run("write_sync", func(b *testing.B) {
				benchmarkSyncedRecord(b, index, len(body))
			})
		})
	}
}

func benchmarkSyncedRecord(b *testing.B, value any, size int) {
	b.Helper()
	dir := b.TempDir()
	path := filepath.Join(dir, "record.json")
	b.ReportAllocs()
	b.SetBytes(int64(size))
	for b.Loop() {
		if err := writeRevisionJSON(path, value); err != nil {
			b.Fatal(err)
		}
		if err := syncDirectory(dir); err != nil {
			b.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(size), "B/record")
}
