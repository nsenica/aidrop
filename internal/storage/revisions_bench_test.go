package storage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// A fixture for estimating snapshot costs before P07 defines the actual format.
type benchmarkReviewSnapshot struct {
	Comments []benchmarkReviewComment `json:"comments"`
	Events   []benchmarkReviewEvent   `json:"events"`
	Retries  map[string]string        `json:"retries"`
}

type benchmarkReviewComment struct {
	ID         string `json:"id"`
	RevisionID string `json:"revision_id"`
	AuthorID   string `json:"author_id"`
	AuthorName string `json:"author_name"`
	AuthorKind string `json:"author_kind"`
	Channel    string `json:"submission_channel"`
	Body       string `json:"body"`
	CreatedAt  string `json:"created_at"`
}

type benchmarkReviewEvent struct {
	Sequence  int    `json:"sequence"`
	CommentID string `json:"comment_id"`
}

func BenchmarkProjectedReviewSnapshot(b *testing.B) {
	for _, size := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			snapshot := benchmarkReviewSnapshot{
				Comments: make([]benchmarkReviewComment, size),
				Events:   make([]benchmarkReviewEvent, size),
				Retries:  make(map[string]string, size),
			}
			for i := range snapshot.Comments {
				id := fmt.Sprintf("%032x", i+1)
				snapshot.Comments[i] = benchmarkReviewComment{
					ID: id, RevisionID: fmt.Sprintf("%032x", size+1),
					AuthorID: fmt.Sprintf("%032x", size+2), AuthorName: "Example reviewer",
					AuthorKind: "human", Channel: "web", Body: strings.Repeat("review text ", 20),
					CreatedAt: "2026-01-01T12:00:00Z",
				}
				snapshot.Events[i] = benchmarkReviewEvent{Sequence: i + 1, CommentID: id}
				snapshot.Retries[fmt.Sprintf("%032x", size+i+3)] = id
			}
			body, err := json.Marshal(snapshot)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("decode", func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					var decoded benchmarkReviewSnapshot
					if err := json.Unmarshal(body, &decoded); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(len(body)), "B/record")
			})
			b.Run("write_sync", func(b *testing.B) {
				benchmarkSyncedRecord(b, snapshot, len(body))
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
