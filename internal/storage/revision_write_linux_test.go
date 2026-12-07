//go:build linux

package storage

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
)

func TestV2KernelShortWritesPreserveHistory(t *testing.T) {
	for _, point := range []string{failRevisionSourceWrite, failRevisionIndexWrite, failRevisionHeadWrite} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			input := zipPublication(t, "site", "committed")
			first := publishTestRevision(t, r, input, false)
			latest := publishTestRevision(t, r, input, true)
			closeTestV2(t, r)

			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestV2KernelShortWriteProbe$")
			cmd.Env = append(os.Environ(), "AIDROP_SHORT_WRITE_VOLUME="+dir, "AIDROP_SHORT_WRITE_POINT="+point)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("short write probe: %v\n%s", err, output)
			}
			r = openTestV2(t, dir)
			assertRevisionIDs(t, r, "alpha", "site", first.RevisionID, latest.RevisionID)
			checkStoredRevision(t, r, first, input)
			checkStoredRevision(t, r, latest, input)
		})
	}
}

func TestV2KernelShortWriteProbe(t *testing.T) {
	dir, point := os.Getenv("AIDROP_SHORT_WRITE_VOLUME"), os.Getenv("AIDROP_SHORT_WRITE_POINT")
	if dir == "" {
		t.Skip("subprocess only")
	}
	r := openTestV2(t, dir)
	signal.Ignore(syscall.SIGXFSZ)
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &original); err != nil {
		t.Fatal(err)
	}
	r.failpoint = func(at string) error {
		if at == point {
			// The kernel writes the first byte and reports EFBIG when Go
			// attempts to complete the remaining write.
			limited := original
			limited.Cur = 1
			return syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited)
		}
		return nil
	}
	_, err := r.ReplaceRevision(NewArtifact{Project: "alpha", Artifact: "site", Format: FormatHTML, Source: []byte("failed source")})
	if restoreErr := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &original); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	stage := strings.TrimSuffix(strings.TrimPrefix(point, "revision-"), "-write")
	var uncertain *UncertainPublicationError
	if !errors.Is(err, syscall.EFBIG) || !strings.Contains(err.Error(), "stage revision "+stage) || errors.As(err, &uncertain) {
		t.Fatalf("short write result = %v", err)
	}
}
